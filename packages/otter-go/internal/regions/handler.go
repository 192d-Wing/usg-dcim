// Package regions holds the HTTP handlers for /api/v1/regions.
// Full CRUD on otter-go since PR #195; Python's regions module is gone.
package regions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/audit"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
)

const (
	capRegionsRead   = "inventory:regions:read"
	capRegionsCreate = "inventory:regions:create"
	capRegionsUpdate = "inventory:regions:update"
)

// Querier is the slice of sqlc-generated *Queries this package uses;
// declared as an interface so tests don't need a live Postgres.
type Querier interface {
	ListRegions(ctx context.Context, arg dbq.ListRegionsParams) ([]dbq.Region, error)
	CountRegions(ctx context.Context, regionIds []uuid.UUID) (int64, error)
	GetRegion(ctx context.Context, id uuid.UUID) (dbq.Region, error)
	CreateRegion(ctx context.Context, arg dbq.CreateRegionParams) (dbq.Region, error)
	UpdateRegion(ctx context.Context, arg dbq.UpdateRegionParams) (dbq.Region, error)
	// Region-scope expansion: ScopedSiteFilter (sites reachable by the
	// caller) → ListRegionIDsForSiteIDs (regions containing those sites)
	// → union with the caller's direct RegionIDs scope dim.
	ListSiteIDsForExpansion(ctx context.Context, arg dbq.ListSiteIDsForExpansionParams) ([]uuid.UUID, error)
	ListRegionIDsForSiteIDs(ctx context.Context, siteIDs []uuid.UUID) ([]uuid.UUID, error)
}

type Handler struct {
	Q     Querier
	Audit audit.Recorder // nil = audit logging disabled (dev/test)
}

func (h *Handler) Mount(r chi.Router) {
	// Read paths gated by inventory:regions:read so the cutover
	// doesn't open a fleet-wide region enumeration to cap-less
	// principals. Per-region ABAC scope filtering is a separate
	// follow-up — see the comment on list() below.
	r.With(auth.RequireCapability(capRegionsRead)).Get("/regions", h.list)
	r.With(auth.RequireCapability(capRegionsRead)).Get("/regions/{id}", h.get)
	r.With(auth.RequireCapability(capRegionsCreate)).Post("/regions", h.create)
	r.With(auth.RequireCapability(capRegionsUpdate)).Patch("/regions/{id}", h.update)
}

// mayChange reports whether the caller may change region id, or create
// one when id is uuid.Nil. A region spans sites, so reaching one of its
// sites is enough to view it but not to change it: a limited caller
// needs the region itself in scope, and can never create one. It writes
// the error response when it returns false.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-3 (Access Enforcement) — region changes bounded by the caller's ABAC scope
func mayChange(w http.ResponseWriter, r *http.Request, id uuid.UUID, capCode string) bool {
	p, _ := auth.From(r.Context())
	s := auth.FindScope(p, capCode)
	if s == nil || s.IsGlobal {
		return true
	}
	if _, ok := s.RegionIDs[id]; ok {
		return true
	}
	httpx.WriteMapped(w, auth.ErrOutsideScope)
	return false
}

type createReq struct {
	Name        string  `json:"name"`
	Code        string  `json:"code"`
	Description *string `json:"description"`
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	var req createReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" || req.Code == "" {
		httpx.Error(w, http.StatusBadRequest, "name and code required")
		return
	}
	if !mayChange(w, r, uuid.Nil, capRegionsCreate) {
		return
	}
	out, err := h.Q.CreateRegion(r.Context(), dbq.CreateRegionParams{
		Name: req.Name, Code: req.Code, Description: req.Description,
	})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	audit.Record(r.Context(), h.Audit, nil, audit.Event{
		Action: "region.create", TargetType: "region", TargetID: out.ID.String(),
	})
	httpx.JSON(w, http.StatusCreated, out)
}

// updateReq uses a custom decoder so we can tell explicit nulls apart
// from absent keys — the same shape Python achieves via Pydantic's
// model_dump(exclude_unset=True). description is nullable; an absent
// key leaves it unchanged, an explicit null clears it.
type updateReq struct {
	Name           *string `json:"name,omitempty"`
	Description    *string `json:"description,omitempty"`
	descriptionSet bool
}

func (u *updateReq) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if v, ok := raw["name"]; ok {
		if err := json.Unmarshal(v, &u.Name); err != nil {
			return err
		}
	}
	if v, ok := raw["description"]; ok {
		u.descriptionSet = true
		if err := json.Unmarshal(v, &u.Description); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "id is not a uuid")
		return
	}
	if !mayChange(w, r, id, capRegionsUpdate) {
		return
	}
	var req updateReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.Error(w, http.StatusBadRequest, "bad request body")
		return
	}
	out, err := h.Q.UpdateRegion(r.Context(), dbq.UpdateRegionParams{
		ID: id, Name: req.Name, DescriptionSet: req.descriptionSet, Description: req.Description,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Error(w, http.StatusNotFound, "region not found")
			return
		}
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	audit.Record(r.Context(), h.Audit, nil, audit.Event{
		Action: "region.update", TargetType: "region", TargetID: id.String(),
	})
	httpx.JSON(w, http.StatusOK, out)
}

// listResponse mirrors the FastAPI Page[RegionOut] shape so finch
// doesn't have to branch on which backend served the request.
type listResponse struct {
	Items  []dbq.Region `json:"items"`
	Total  int64        `json:"total"`
	Limit  int32        `json:"limit"`
	Offset int32        `json:"offset"`
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := httpx.PageBounds(q)

	// ABAC: scoped principals see only regions they were directly
	// granted plus regions whose sites they can reach. Mirrors Python's
	// list_regions filter. Global principals get nil, which the SQL
	// treats as "no filter."
	p, _ := auth.From(r.Context())
	regionIDs, scoped, err := auth.ScopedRegionFilter(r.Context(), h.Q, p, capRegionsRead)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	if scoped && len(regionIDs) == 0 {
		httpx.JSON(w, http.StatusOK, listResponse{
			Items: []dbq.Region{}, Total: 0, Limit: limit, Offset: offset,
		})
		return
	}
	params := dbq.ListRegionsParams{Limit: limit, Offset: offset, RegionIds: regionIDs}

	items, err := h.Q.ListRegions(r.Context(), params)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	total, err := h.Q.CountRegions(r.Context(), regionIDs)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, listResponse{
		Items: items, Total: total, Limit: limit, Offset: offset,
	})
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "id is not a uuid")
		return
	}
	region, err := h.Q.GetRegion(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Error(w, http.StatusNotFound, "region not found")
			return
		}
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	// Per-row ABAC: a scoped principal can't get-by-id outside their
	// reachable region set.
	p, _ := auth.From(r.Context())
	if serr := auth.EnforceRegionScope(r.Context(), h.Q, p, region.ID, capRegionsRead); serr != nil {
		status, msg := httpx.Mapped(serr)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, region)
}

// Shared with sites — small enough to duplicate; promote to httpx if a
// third resource needs it.
