package dashboards

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
)

const msgNoPrincipal = "no principal"

// siteInScope reports whether siteID is within the caller's scope for
// the dashboards. It writes the error response when it returns false.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-3 (Access Enforcement) — single-object dashboards bounded by the caller's ABAC scope
func (h *Handler) siteInScope(w http.ResponseWriter, r *http.Request, siteID uuid.UUID) bool {
	p, ok := auth.From(r.Context())
	if !ok {
		httpx.Error(w, http.StatusInternalServerError, msgNoPrincipal)
		return false
	}
	if err := auth.EnforceSiteScope(r.Context(), h.Q, p, siteID, capDashboardsRead); err != nil {
		httpx.Error(w, http.StatusForbidden, err.Error())
		return false
	}
	return true
}

// scopeSiteIDs returns the site filter for the multi-site dashboards:
// nil when the caller has no site limit, otherwise the sites they can
// reach. An empty, non-nil slice reaches Postgres as '{}' and matches
// no site. It writes the error response when it returns false.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-3 (Access Enforcement) — enterprise rollups bounded by the caller's ABAC scope
func (h *Handler) scopeSiteIDs(w http.ResponseWriter, r *http.Request) ([]uuid.UUID, bool) {
	p, ok := auth.From(r.Context())
	if !ok {
		httpx.Error(w, http.StatusInternalServerError, msgNoPrincipal)
		return nil, false
	}
	ids, _, err := auth.ScopedSiteFilter(r.Context(), h.Q, p, capDashboardsRead)
	if err != nil {
		mapErr(w, err)
		return nil, false
	}
	return ids, true
}
