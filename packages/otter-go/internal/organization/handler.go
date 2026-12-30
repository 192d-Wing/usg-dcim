// Package organization serves /api/v1/organizations. Callers limited by
// scope see and update only their own organizations; creating and deleting
// one, and changing its name or ARIN handle, needs the capability without a
// limit.
package organization

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/audit"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
)

type Querier interface {
	ListOrganizations(ctx context.Context, arg dbq.ListOrganizationsParams) ([]dbq.Organization, error)
	CountOrganizations(ctx context.Context, scopeOrgIds []uuid.UUID) (int64, error)
	GetOrganization(ctx context.Context, id uuid.UUID) (dbq.Organization, error)
	CreateOrganization(ctx context.Context, arg dbq.CreateOrganizationParams) (dbq.Organization, error)
	UpdateOrganization(ctx context.Context, arg dbq.UpdateOrganizationParams) (dbq.Organization, error)
	CountAsnsForOrganization(ctx context.Context, orgID uuid.UUID) (int64, error)
	DeleteOrganization(ctx context.Context, id uuid.UUID) error
}

const (
	capCreate = "inventory:organizations:create"
	capUpdate = "inventory:organizations:update"
	capDelete = "inventory:organizations:delete"

	msgNotFound = "organization not found"
)

// viewCaps are the capabilities whose screens show an organization or offer
// a choice of them. Holding any of them shows the organizations in its scope.
var viewCaps = []string{
	"inventory:organizations:read", capUpdate,
	"lir:requests:create", "lir:requests:read", "lir:allocations:read",
	"nicreg:requests:create", "nicreg:requests:read",
	"routing:asns:read",
	"admin:users:update", // limits a role assignment to an organization
}

// VisibleTo returns the organizations p may see, for a scope_org_ids SQL
// parameter; see auth.ScopedOrganizationFilter. The list and other packages
// share it, so that they agree on what is hidden.
func VisibleTo(p auth.Principal) (ids []uuid.UUID, scoped bool) {
	return auth.ScopedOrganizationFilter(p, viewCaps...)
}

type Handler struct {
	Q     Querier
	Audit audit.Recorder
}

// Mount adds the organization routes. The two reads need no capability: a
// caller without a relevant one sees no organizations.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-3 (Access Enforcement) — organizations limited to the caller's scope
func (h *Handler) Mount(r chi.Router) {
	r.Route("/organizations", func(r chi.Router) {
		r.Get("/", h.list)
		r.Get("/{id}", h.get)
		r.With(auth.RequireGlobalCapability(capCreate)).Post("/", h.create)
		r.With(auth.RequireCapability(capUpdate)).Patch("/{id}", h.update)
		r.With(auth.RequireGlobalCapability(capDelete)).Delete("/{id}", h.delete)
	})
}

type listResponse struct {
	Items  []dbq.Organization `json:"items"`
	Total  int64              `json:"total"`
	Limit  int32              `json:"limit"`
	Offset int32              `json:"offset"`
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.From(r.Context())
	if !ok {
		httpx.Error(w, http.StatusUnauthorized, "missing principal")
		return
	}
	limit, offset := httpx.PageBounds(r.URL.Query())
	orgIDs, scoped := VisibleTo(p)
	if scoped && len(orgIDs) == 0 {
		httpx.JSON(w, http.StatusOK, listResponse{Items: []dbq.Organization{}, Limit: limit, Offset: offset})
		return
	}
	items, err := h.Q.ListOrganizations(r.Context(), dbq.ListOrganizationsParams{Limit: limit, Offset: offset, ScopeOrgIds: orgIDs})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	total, err := h.Q.CountOrganizations(r.Context(), orgIDs)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	if items == nil {
		items = []dbq.Organization{}
	}
	httpx.JSON(w, http.StatusOK, listResponse{Items: items, Total: total, Limit: limit, Offset: offset})
}

// inScope reports whether one of codes covers the organization. Check it
// before any query, and answer as for a missing one when it is false.
func inScope(p auth.Principal, id uuid.UUID, codes ...string) bool {
	ids, scoped := auth.ScopedOrganizationFilter(p, codes...)
	return !scoped || slices.Contains(ids, id)
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.From(r.Context())
	if !ok {
		httpx.Error(w, http.StatusUnauthorized, "missing principal")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "id is not a uuid")
		return
	}
	if !inScope(p, id, viewCaps...) {
		httpx.Error(w, http.StatusNotFound, msgNotFound)
		return
	}
	obj, err := h.Q.GetOrganization(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Error(w, http.StatusNotFound, msgNotFound)
			return
		}
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, obj)
}
