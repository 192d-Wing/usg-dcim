// Bulk asset upsert (PR 69). Ports POST /assets/bulk from
// api/inventory.py:755. Upserts keyed on (manufacturer, serial) —
// rows with both fields find an existing asset and replace its
// mutable fields; rows missing either field always insert.
//
// Per-row ABAC: site-scope enforcement runs per row (matches the
// pattern established for IPAM bulk in PR 67/68). A row whose
// site_id is outside the caller's scope, or that matches an asset
// outside it, fails just that row, not the whole batch. The Python
// bulk handler omits this check; the Go port is stricter for parity
// with the rest of the codebase.
package assets

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/audit"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
	"github.com/usg-dcim/packages/otter-go/internal/links"
)

// bulkResult mirrors schemas.common.BulkResult so the wire shape is
// identical across backends. `errors[]` is always a non-nil slice
// so the JSON serialization is `[]` not `null` on success.
type bulkResult struct {
	Inserted int              `json:"inserted"`
	Updated  int              `json:"updated"`
	Skipped  int              `json:"skipped"`
	Failed   int              `json:"failed"`
	Errors   []map[string]any `json:"errors"`

	sites map[uuid.UUID]struct{} // named by a row or matched, for the audit row
}

// maxAuditSites limits the site list in the audit row of an upload.
const maxAuditSites = 100

func (h *Handler) bulkUpsert(w http.ResponseWriter, r *http.Request) {
	var rows []createReq
	if err := json.NewDecoder(r.Body).Decode(&rows); err != nil {
		httpx.Error(w, http.StatusBadRequest, "payload must be a JSON array")
		return
	}
	out := bulkResult{Errors: []map[string]any{}, sites: map[uuid.UUID]struct{}{}}
	for i, row := range rows {
		h.bulkUpsertRow(r.Context(), i, row, &out)
	}
	sites := make([]string, 0, len(out.sites))
	for id := range out.sites {
		sites = append(sites, id.String())
	}
	slices.Sort(sites)
	// One audit row per batch — matches Python (single record after
	// the loop with aggregate counts in metadata).
	//
	// COMPLIANCE MAPPING:
	// - NIST 800-53: AU-3 (Content of Audit Records) — what an upload changed, refused and where
	audit.Record(r.Context(), h.Audit, nil, audit.Event{
		Action:     "asset.bulk_upsert",
		TargetType: "asset",
		Failure:    out.Failed > 0 && out.Inserted+out.Updated == 0,
		Metadata: map[string]any{
			"inserted": out.Inserted, "updated": out.Updated, "failed": out.Failed,
			"site_ids": sites[:min(len(sites), maxAuditSites)], "site_count": len(sites),
		},
	})
	httpx.JSON(w, http.StatusOK, out)
}

// bulkUpsertRow runs the per-row find-or-insert. Split from the
// loop body so the row-error path is one place.
func (h *Handler) bulkUpsertRow(
	ctx context.Context, i int, row createReq, out *bulkResult,
) {
	addErr := func(msg string) {
		out.Failed++
		serial := ""
		if row.Serial != nil {
			serial = *row.Serial
		}
		out.Errors = append(out.Errors, map[string]any{
			"row":    i,
			"serial": serial,
			"error":  msg,
		})
	}
	refuse := func(err error) {
		_, msg := links.Mapped(err)
		addErr(msg)
	}
	if row.SiteID != uuid.Nil {
		out.sites[row.SiteID] = struct{}{}
	}
	if row.SiteID == uuid.Nil || row.Name == "" || row.Kind == "" {
		addErr("site_id, name, kind required")
		return
	}
	if msg := badChoice(row); msg != "" {
		addErr(msg)
		return
	}
	// Per-row site-scope check (PR 67/68 pattern). The Python
	// handler omits this; we do it here for consistency with the
	// rest of the bulk surface.
	p, _ := auth.From(ctx)
	if err := auth.EnforceSiteScope(ctx, h.Q, p, row.SiteID, "inventory:bulk:execute"); err != nil {
		refuse(err)
		return
	}

	// Upsert key: both manufacturer and serial must be set, else
	// we always insert (matches Python's existing=None branch).
	var existing *dbq.Asset
	if row.Manufacturer != nil && *row.Manufacturer != "" &&
		row.Serial != nil && *row.Serial != "" {
		a, err := h.Q.FindAssetByManufacturerSerial(ctx, dbq.FindAssetByManufacturerSerialParams{Manufacturer: *row.Manufacturer, Serial: *row.Serial})
		if err == nil {
			existing = &a
		} else if !errors.Is(err, pgx.ErrNoRows) {
			refuse(err)
			return
		}
	}

	if existing == nil {
		h.bulkInsert(ctx, row, out, refuse)
		return
	}
	// The match can be at another site than the row says.
	out.sites[existing.SiteID] = struct{}{}
	if err := auth.EnforceSiteScope(ctx, h.Q, p, existing.SiteID, "inventory:bulk:execute"); err != nil {
		if errors.Is(err, auth.ErrOutsideScope) {
			addErr("manufacturer and serial match an asset at another site, outside your scope")
		} else {
			refuse(err)
		}
		return
	}
	if existing.SiteID != row.SiteID && links.Changed(row.RackID, existing.RackID) != nil {
		addErr("manufacturer and serial match an asset at another site, so its rack cannot be changed here")
		return
	}
	h.bulkUpdate(ctx, *existing, row, out, refuse)
}

// badChoice names the first field of a row that must be one of a few
// values and is not, or returns "". The database would refuse the value
// too, but its text is not for the client.
func badChoice(row createReq) string {
	pduSide := ""
	if row.PduSide != nil {
		pduSide = *row.PduSide
	}
	for _, f := range []struct {
		name, value string
		allowed     []string
	}{
		{"kind", row.Kind, []string{"server", "switch", "router", "pdu", "ups", "crac", "sensor", "storage", "chassis", "blade", "other", "patch_panel"}},
		{"face", row.Face, []string{"front", "rear"}},
		{"mount", row.Mount, []string{"rack", "vertical-left", "vertical-right"}},
		{"pdu_side", pduSide, []string{"A", "B", "C"}},
		{"lifecycle_state", row.LifecycleState, []string{"planned", "staged", "active", "maintenance", "decommissioned", "retired"}},
	} {
		if f.value != "" && !slices.Contains(f.allowed, f.value) {
			return f.name + " must be one of " + strings.Join(f.allowed, ", ")
		}
	}
	return ""
}

func (h *Handler) bulkInsert(
	ctx context.Context, row createReq, out *bulkResult, refuse func(error),
) {
	if err := h.checkPlace(ctx, row); err != nil {
		refuse(err)
		return
	}
	face := row.Face
	if face == "" {
		face = "front"
	}
	mount := row.Mount
	if mount == "" {
		mount = "rack"
	}
	lifecycle := row.LifecycleState
	if lifecycle == "" {
		lifecycle = "active"
	}
	_, err := h.Q.CreateAsset(ctx, dbq.CreateAssetParams{
		SiteID: row.SiteID, RackID: row.RackID, ParentAssetID: row.ParentAssetID,
		Name: row.Name, Hostname: row.Hostname, Kind: row.Kind,
		Manufacturer: row.Manufacturer, Model: row.Model, Serial: row.Serial,
		Firmware: row.Firmware, RackPositionU: row.RackPositionU, RackUnits: row.RackUnits,
		Face: face, Mount: mount, PduSide: row.PduSide,
		PsuCount: row.PsuCount, PortCount: row.PortCount,
		MgmtIP: row.MgmtIP, MgmtProtocol: row.MgmtProtocol, MgmtPort: row.MgmtPort,
		MgmtCredentialsRef: row.MgmtCredentialsRef,
		LifecycleState:     lifecycle, MetadataJson: row.MetadataJson,
	})
	if err != nil {
		refuse(err)
		return
	}
	out.Inserted++
}

func (h *Handler) bulkUpdate(
	ctx context.Context, existing dbq.Asset, row createReq,
	out *bulkResult, refuse func(error),
) {
	// Python's upsert calls setattr on every field including
	// site_id / kind / manufacturer / serial. UpdateAsset
	// deliberately treats those as immutable — they're either the
	// upsert key (manufacturer, serial) or the placement contract
	// (site_id, kind). Operators who need to relocate or retype an
	// asset migrate via a delete + insert.
	if err := links.SameSite(ctx, links.Changed(row.RackID, existing.RackID), existing.SiteID, "rack", h.rackSite); err != nil {
		refuse(err)
		return
	}
	face := row.Face
	if face == "" {
		face = "front"
	}
	mount := row.Mount
	if mount == "" {
		mount = "rack"
	}
	lifecycle := row.LifecycleState
	if lifecycle == "" {
		lifecycle = existing.LifecycleState
	}
	params := dbq.UpdateAssetParams{
		ID:               existing.ID,
		Name:             &row.Name,
		HostnameSet:      true, Hostname: row.Hostname,
		RackIDSet:        true, RackID: row.RackID,
		RackPositionUSet: true, RackPositionU: row.RackPositionU,
		RackUnitsSet:     true, RackUnits: row.RackUnits,
		Face: &face, Mount: &mount,
		PduSideSet:      true, PduSide: row.PduSide,
		PsuCountSet:     true, PsuCount: row.PsuCount,
		PortCountSet:    true, PortCount: row.PortCount,
		MgmtIPSet:       true, MgmtIP: row.MgmtIP,
		MgmtProtocolSet: true, MgmtProtocol: row.MgmtProtocol,
		MgmtPortSet:     true, MgmtPort: row.MgmtPort,
		FirmwareSet:     true, Firmware: row.Firmware,
		LifecycleState:  &lifecycle,
		MetadataJson:    row.MetadataJson,
	}
	// A row for another site that names no rack says nothing about where
	// the asset is, so its place stays.
	if existing.SiteID != row.SiteID && row.RackID == nil {
		params.RackIDSet, params.RackPositionUSet, params.RackUnitsSet = false, false, false
		params.Face, params.Mount = nil, nil
	}
	_, err := h.Q.UpdateAsset(ctx, params)
	if err != nil {
		refuse(err)
		return
	}
	out.Updated++
}
