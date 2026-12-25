// Package collectors serves /api/v1/collectors: list/get plus the
// enroll + heartbeat write paths and config/enabled/decommission
// mutations. Wire shapes, capability codes, and audit-event shapes
// match Python's api/collectors.py so the cutover flips ingress
// without observable behavior change.
package collectors

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/audit"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
)

const (
	capCollectorsRead   = "collectors:collectors:read"
	capCollectorsUpdate = "collectors:collectors:update"
	capCollectorsEnroll = "collectors:collectors:enroll"
	capIngestWrite      = "collectors:ingest:write"
)

type Querier interface {
	ListCollectors(ctx context.Context, arg dbq.ListCollectorsParams) ([]dbq.ListCollectorsRow, error)
	CountCollectors(ctx context.Context, arg dbq.CountCollectorsParams) (int64, error)
	GetCollector(ctx context.Context, id uuid.UUID) (dbq.GetCollectorRow, error)
	EnrollCollector(ctx context.Context, arg dbq.EnrollCollectorParams) (dbq.EnrollCollectorRow, error)
	HeartbeatCollector(ctx context.Context, arg dbq.HeartbeatCollectorParams) (json.RawMessage, error)
	InsertCollectorHeartbeat(ctx context.Context, arg dbq.InsertCollectorHeartbeatParams) error
	SetCollectorConfigOverrides(ctx context.Context, arg dbq.SetCollectorConfigOverridesParams) (dbq.SetCollectorConfigOverridesRow, error)
	SetCollectorEnabled(ctx context.Context, arg dbq.SetCollectorEnabledParams) (dbq.SetCollectorEnabledRow, error)
	DecommissionCollector(ctx context.Context, id uuid.UUID) (dbq.DecommissionCollectorRow, error)

	// Site-scope dependencies: ScopedSiteFilter for list, EnforceSiteScope
	// for everything that names one collector or site.
	ListSiteIDsForExpansion(ctx context.Context, arg dbq.ListSiteIDsForExpansionParams) ([]uuid.UUID, error)
	GetSiteRegionID(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	GetSiteOrganizationID(ctx context.Context, id uuid.UUID) (*uuid.UUID, error)
	ListSiteGroupIDsForSite(ctx context.Context, siteID uuid.UUID) ([]uuid.UUID, error)
}

type Handler struct {
	Q     Querier
	Audit audit.Recorder
}

func (h *Handler) Mount(r chi.Router) {
	r.Route("/collectors", func(r chi.Router) {
		r.With(auth.RequireCapability(capCollectorsRead)).Get("/", h.list)
		r.With(auth.RequireCapability(capCollectorsRead)).Get("/{id}", h.get)
		r.With(auth.RequireCapability(capCollectorsEnroll)).Post("/enroll", h.enroll)
		r.With(auth.RequireCapability(capIngestWrite)).Post("/{id}/heartbeat", h.heartbeat)
		r.With(auth.RequireCapability(capCollectorsUpdate)).Patch("/{id}/config", h.patchConfig)
		r.With(auth.RequireCapability(capCollectorsUpdate)).Patch("/{id}/enabled", h.patchEnabled)
		r.With(auth.RequireCapability(capCollectorsUpdate)).Delete("/{id}", h.decommission)
	})
}

type listResponse struct {
	Items  []dbq.ListCollectorsRow `json:"items"`
	Total  int64           `json:"total"`
	Limit  int32           `json:"limit"`
	Offset int32           `json:"offset"`
}

// list returns the collectors at sites in the caller's scope.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-3 (Access Enforcement) — collector views bounded by the caller's ABAC scope
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := httpx.PageBounds(q)

	p, _ := auth.From(r.Context())
	scopeSiteIDs, scoped, err := auth.ScopedSiteFilter(r.Context(), h.Q, p, capCollectorsRead)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	if scoped && len(scopeSiteIDs) == 0 {
		httpx.JSON(w, http.StatusOK, listResponse{Items: []dbq.ListCollectorsRow{}, Limit: limit, Offset: offset})
		return
	}

	params := dbq.ListCollectorsParams{
		Limit:        limit,
		Offset:       offset,
		Status:       strPtr(q.Get("status")),
		ScopeSiteIds: scopeSiteIDs,
	}
	if v := q.Get("site_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, "site_id is not a uuid")
			return
		}
		params.SiteID = &id
	}

	items, err := h.Q.ListCollectors(r.Context(), params)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	total, err := h.Q.CountCollectors(r.Context(), dbq.CountCollectorsParams{
		SiteID: params.SiteID, Status: params.Status, ScopeSiteIds: scopeSiteIDs,
	})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, listResponse{Items: items, Total: total, Limit: limit, Offset: offset})
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "id is not a uuid")
		return
	}
	obj, ok := h.collectorInScope(w, r, id, capCollectorsRead)
	if !ok {
		return
	}
	httpx.JSON(w, http.StatusOK, obj)
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
