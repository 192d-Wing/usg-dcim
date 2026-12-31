// Return lifecycle handlers.
//
//	POST /allocations/{id}/return-request  (tenant)
//	POST /allocations/{id}/return-confirm  (NIC)
//
// State machine on lir_allocations.status:
//
//	active ─request─▶ return_requested ─confirm─▶ returned
//
// Confirm also flips arin_status from 'registered' to 'removing' so
// the worker picks the row up and calls Reg-RWS DELETE. Rows that
// never reached ARIN (arin_status='none' / 'failed' / etc) skip the
// remove path — there's nothing upstream to deassign.
//
// Confirm releases the block too: a database trigger (migration 00072)
// deletes the tenant's supernet with the status change, or refuses both.
package lir

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/audit"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
)

// ---- return-request (tenant) ----

type returnRequestReq struct {
	Reason string `json:"reason"`
}

func (h *Handler) requestReturnAllocation(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.From(r.Context())
	id, ok := parseUUIDParam(w, r, "id")
	if !ok {
		return
	}
	var body returnRequestReq
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Reason == "" {
		httpx.Error(w, http.StatusUnprocessableEntity, "reason is required")
		return
	}
	existing, err := h.Q.GetLirAllocation(r.Context(), id)
	if err != nil {
		mapErr(w, err, msgAllocationNotFound)
		return
	}
	if scope := auth.FindScope(p, capAllocationsReturnRequest); scope != nil && !scope.OrganizationMatches(existing.OrganizationID) {
		httpx.Error(w, http.StatusNotFound, msgAllocationNotFound)
		return
	}
	if existing.Status != "active" {
		httpx.Error(w, http.StatusConflict,
			"allocation must be 'active' to request return")
		return
	}
	out, err := h.Q.RequestReturnLirAllocation(r.Context(), dbq.RequestReturnLirAllocationParams{
		ID: id, ReturnRequestedByUserID: p.Subject, ReturnReason: body.Reason,
	})
	if err != nil {
		// Atomic UPDATE matches only status='active'; a racer that
		// flipped first makes RETURNING empty (pgx.ErrNoRows). 409.
		status, msg := httpx.Mapped(err)
		if status == http.StatusNotFound {
			httpx.Error(w, http.StatusConflict,
				"allocation raced out of 'active' state; re-fetch and retry")
			return
		}
		httpx.Error(w, status, msg)
		return
	}
	audit.Record(r.Context(), h.Audit, nil, audit.Event{
		Action: "lir.allocation.return-request", TargetType: "lir_allocation",
		TargetID: id.String(),
		Metadata: map[string]any{"reason": body.Reason},
	})
	httpx.JSON(w, http.StatusOK, out)
}

// ---- return-confirm (NIC) ----

type returnConfirmReq struct {
	Notes *string `json:"notes"`
}

const msgBlockInUse = "the block is still in use; delete its subnets and child supernets, then confirm the return again"

// blockInUse reports whether a return failed because subnets or child
// supernets still refer to the block. The database names the table that
// holds the reference.
func blockInUse(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503" &&
		(pgErr.TableName == "subnets" || pgErr.TableName == "supernets")
}

func (h *Handler) supernetExists(ctx context.Context, id uuid.UUID) (bool, error) {
	_, err := h.Q.GetSupernetForLirAttach(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// supernetOutcome says, for the audit row, what a confirmed return did to
// the tenant's supernet. before is whether it was there just before: until
// the return, the database lets nobody else delete it, so there before and
// gone now means that the return deleted it. The fabric and VRF are left
// out, because a move could change them after they were read; the audit row
// of the move has them.
func (h *Handler) supernetOutcome(ctx context.Context, id uuid.UUID, before bool) string {
	if !before {
		return "was already gone from IPAM"
	}
	switch after, err := h.supernetExists(ctx, id); {
	case err != nil:
		httpx.Mapped(err) // for the log; the return is done
		return "not known"
	case after: // the schema is older than migration 00072
		return "still in IPAM"
	}
	return "deleted from IPAM"
}

// confirmReturnAllocation ends an allocation. The former tenant loses the
// block in the same statement, or nothing changes.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-3 (Access Enforcement) — the block stops belonging to the tenant with the decision
// - NIST 800-53: AU-3 (Content of Audit Records) — the row names the block, its prefix and its former owner, and says whether the supernet was deleted
//
// POAM: the range can be given out again before ARIN has removed the old
// registration, also when the removal failed or the worker is off.
// POAM: DHCP scopes, DNS records and BGP announcements for the range are
// neither checked nor removed; the registry has to look.
func (h *Handler) confirmReturnAllocation(w http.ResponseWriter, r *http.Request) {
	p, ok := mayDecide(w, r, capAllocationsReturnConfirm)
	if !ok {
		return
	}
	id, ok := parseUUIDParam(w, r, "id")
	if !ok {
		return
	}
	var body returnConfirmReq
	if !httpx.DecodeOptionalJSON(w, r, &body) {
		return
	}
	existing, err := h.Q.GetLirAllocation(r.Context(), id)
	if err != nil {
		mapErr(w, err, msgAllocationNotFound)
		return
	}
	if existing.Status != "return_requested" {
		httpx.Error(w, http.StatusConflict,
			"allocation must be 'return_requested' to confirm return")
		return
	}
	before, err := h.supernetExists(r.Context(), existing.TenantSupernetID)
	if err != nil {
		httpx.WriteMapped(w, err)
		return
	}
	out, err := h.Q.ConfirmReturnLirAllocation(r.Context(), dbq.ConfirmReturnLirAllocationParams{
		ID: id, ReturnedByUserID: p.Subject,
	})
	if err != nil {
		status, msg := httpx.Mapped(err) // logs a block in use too
		if blockInUse(err) {
			msg = msgBlockInUse
		}
		if status == http.StatusNotFound {
			httpx.Error(w, http.StatusConflict,
				"allocation raced out of 'return_requested'; re-fetch and retry")
			return
		}
		httpx.Error(w, status, msg)
		return
	}
	meta := map[string]any{
		"prior_arin_status":  existing.ArinStatus,
		"new_arin_status":    out.ArinStatus,
		"tenant_supernet_id": out.TenantSupernetID.String(),
		"tenant_supernet":    h.supernetOutcome(r.Context(), out.TenantSupernetID, before),
		"prefix":             out.Prefix,
		"organization_id":    out.OrganizationID.String(),
	}
	if body.Notes != nil {
		meta["notes"] = *body.Notes
	}
	audit.Record(r.Context(), h.Audit, nil, audit.Event{
		Action: "lir.allocation.return-confirm", TargetType: "lir_allocation",
		TargetID: id.String(),
		Metadata: meta,
	})
	httpx.JSON(w, http.StatusOK, out)
}
