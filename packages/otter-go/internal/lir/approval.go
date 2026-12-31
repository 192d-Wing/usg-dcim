// Approval engine + reject handler. Approval picks a free prefix
// inside the pool's source supernets (via the Go carver), then runs
// the atomic CTE in ApproveLirRequest to insert the tenant Supernet,
// insert the LirAllocation, and flip the request to 'approved' as a
// single statement. Approvals do this one at a time: see giveOut.
//
// Family-vs-pool, status-must-be-pending, and pool-enabled validations
// happen up front so an obvious bad approval bubbles up as 4xx rather
// than landing in the CTE and rolling back. The carver runs over all
// source supernets in order; first-fit lowest-prefix wins. If every
// supernet is exhausted at the requested size, the handler returns
// 409 — the request stays pending so the NIC can redirect to a
// different pool.
package lir

import (
	"context"
	"errors"
	"net/http"
	"net/netip"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/audit"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
)

// ---- who may decide ----

// mayDecide is the one place that says who decides on requests, returns and
// ARIN retries: NIC staff, who hold capCode without a scope limit. A limit to
// an organization is not enough, or a limited tenant could approve its own
// request. Who made a request is checked in loadApprovableRequest.
// Ask it before loading anything, so that a refusal does not tell whether the
// request or allocation exists. It writes the refusal itself.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-3 (Access Enforcement) — decisions need an unlimited grant
// - NIST 800-53: AC-5 (Separation of Duties), in part — a grant limited to an organization cannot decide; see approveRequest for one's own request
func mayDecide(w http.ResponseWriter, r *http.Request, capCode string) (auth.Principal, bool) {
	p, _ := auth.From(r.Context())
	if !auth.HoldsGlobally(p, capCode) {
		httpx.Error(w, http.StatusForbidden, capCode+" is limited by scope; this change needs it without a limit")
		return p, false
	}
	return p, true
}

// ---- approve ----

type approveReq struct {
	ApprovedPoolID *string `json:"approved_pool_id"` // override; nil = use request.pool_id
	Notes          *string `json:"notes"`
}

type approveResponse struct {
	Request    dbq.LirRequest    `json:"request"`
	Allocation dbq.LirAllocation `json:"allocation"`
}

// approveRequest gives the requested space. Nobody approves a request they
// made, and there is no way around that.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-5 (Separation of Duties), in part — the account that made a request cannot approve it; one person with two accounts is not detected, and confirming a return is not covered
func (h *Handler) approveRequest(w http.ResponseWriter, r *http.Request) {
	p, ok := mayDecide(w, r, capRequestsApprove)
	if !ok {
		return
	}
	requestID, ok := parseUUIDParam(w, r, "id")
	if !ok {
		return
	}
	var body approveReq
	if !httpx.DecodeOptionalJSON(w, r, &body) {
		return
	}
	existing, ok := h.loadApprovableRequest(r, w, p, requestID)
	if !ok {
		return
	}
	poolIDPtr, ok := resolveApprovedPoolID(w, body.ApprovedPoolID, existing.PoolID)
	if !ok {
		return
	}
	poolID := *poolIDPtr
	pool, ok := h.validatePoolForApproval(r, w, poolID, existing)
	if !ok {
		return
	}
	// Initial ARIN status: 'pending' iff the pool has an upstream
	// handle to reassign under; otherwise 'none'. Phase 5 wires the
	// worker that drains 'pending' / 'failed' rows.
	arinInit := "none"
	if pool.ArinParentNetHandle != nil && *pool.ArinParentNetHandle != "" {
		arinInit = "pending"
	}
	// Carve purpose: request's purpose wins; pool default fills the gap.
	purpose := existing.Purpose
	if purpose == nil {
		purpose = pool.DefaultSupernetPurpose
	}
	result, err := h.giveOut(r.Context(), int(existing.PrefixLength), dbq.ApproveLirRequestParams{
		RequestID:         requestID,
		DecidedByUserID:   p.Subject,
		DecisionNotes:     body.Notes,
		ApprovedPoolID:    poolID,
		OrganizationID:    existing.OrganizationID,
		SupernetPurpose:   purpose,
		ArinInitialStatus: arinInit,
	})
	if err != nil {
		writeApprovalError(w, err)
		return
	}
	h.respondApprovalSuccess(r.Context(), w, requestID, poolID, result.Prefix, arinInit, result)
}

// giveOut picks a free range and approves the request with it, or changes
// nothing. params lacks the range and where the block goes; giveOut adds
// them. The lock comes first, so that the range is free of what every
// earlier approval gave out. It writes no response, as the commit can still
// fail.
//
// The steps use only the transaction's queries, never h.Q: approvals that
// wait for the lock can hold every other connection.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: SI-10 (Information Input Validation) — a range is not given out while another allocation from a source in the same fabric and VRF holds it; for what is not checked see ListAllocatedPrefixesInPool
func (h *Handler) giveOut(ctx context.Context, prefixLen int, params dbq.ApproveLirRequestParams) (dbq.ApproveLirRequestRow, error) {
	var result dbq.ApproveLirRequestRow
	run := func(q Querier) (err error) {
		if err = q.LockLirApprovals(ctx); err != nil {
			return err
		}
		params.PoolSupernetID, params.Prefix, err = carveForApproval(ctx, q, params.ApprovedPoolID, prefixLen)
		if err != nil {
			return err
		}
		// Landing fabric (system row from migration 0065).
		landing, err := q.GetLandingFabric(ctx, LandingFabricSlug)
		if errors.Is(err, pgx.ErrNoRows) {
			// Loud: the system fabric should always be present. 500
			// here (rather than 404) so the operator sees something
			// is fundamentally wrong with the deployment.
			return &refusal{http.StatusInternalServerError,
				"landing fabric not found; deployment is missing migration 0065 seed"}
		}
		if err != nil {
			return err
		}
		params.LandingFabricID, params.LandingVrfID = landing.FabricID, landing.DefaultVrfID
		result, err = q.ApproveLirRequest(ctx, params)
		if errors.Is(err, pgx.ErrNoRows) {
			// The CTE matches lir_requests on (id, status='pending_approval');
			// a racer that flipped the row to another state after our
			// pre-fetch makes RETURNING empty. The row exists, it just
			// isn't approvable.
			return &refusal{http.StatusConflict,
				"request raced out of pending_approval; re-fetch and retry"}
		}
		return err
	}
	var err error
	if h.Pool == nil {
		err = run(h.Q)
	} else {
		// Not the server's default: the reads after the lock need a new snapshot.
		err = pgx.BeginTxFunc(ctx, h.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted},
			func(tx pgx.Tx) error { return run(dbq.New(tx)) })
	}
	return result, err
}

// refusal is an approval's answer for a cause the client can be told.
type refusal struct {
	status int
	msg    string
}

func (e *refusal) Error() string { return e.msg }

// writeApprovalError answers for an error from giveOut. Anything but a
// refusal gets the general mapping.
func writeApprovalError(w http.ResponseWriter, err error) {
	var no *refusal
	if errors.As(err, &no) {
		httpx.Error(w, no.status, no.msg)
		return
	}
	httpx.WriteMapped(w, err)
}

// respondApprovalSuccess emits the audit event and writes the
// response using the rows the CTE already returned. Earlier shape
// fired two extra GetLirRequest + GetLirAllocation queries to
// rebuild the response — wasteful since the CTE's SELECT now
// includes both row shapes.
func (h *Handler) respondApprovalSuccess(
	ctx context.Context, w http.ResponseWriter,
	requestID, poolID uuid.UUID, chosenPrefix, arinInit string,
	result dbq.ApproveLirRequestRow,
) {
	req, alloc := splitApprovalRow(result)
	audit.Record(ctx, h.Audit, nil, audit.Event{
		Action: "lir.request.approve", TargetType: "lir_request",
		TargetID: requestID.String(),
		Metadata: map[string]any{
			"allocation_id":      alloc.ID.String(),
			"tenant_supernet_id": alloc.TenantSupernetID.String(),
			"approved_pool_id":   poolID.String(),
			"prefix":             chosenPrefix,
			"arin_initial":       arinInit,
		},
	})
	httpx.JSON(w, http.StatusOK, approveResponse{
		Request: req, Allocation: alloc,
	})
}

// splitApprovalRow unpacks the CTE's flat SELECT (18 LirRequest
// columns then 22 LirAllocation columns, collision-suffixed _2 by
// sqlc) back into the two entities the response shape carries.
func splitApprovalRow(r dbq.ApproveLirRequestRow) (dbq.LirRequest, dbq.LirAllocation) {
	req := dbq.LirRequest{
		ID: r.ID, OrganizationID: r.OrganizationID,
		RequesterUserID: r.RequesterUserID, PoolID: r.PoolID,
		SiteID: r.SiteID, IPFamily: r.IPFamily,
		PrefixLength: r.PrefixLength, Purpose: r.Purpose,
		Classification: r.Classification, Justification: r.Justification,
		Status: r.Status, SubmittedAt: r.SubmittedAt,
		DecidedAt: r.DecidedAt, DecidedByUserID: r.DecidedByUserID,
		DecisionNotes: r.DecisionNotes, ApprovedPoolID: r.ApprovedPoolID,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
	alloc := dbq.LirAllocation{
		ID: r.ID_2, RequestID: r.RequestID,
		OrganizationID: r.OrganizationID_2, PoolID: r.PoolID_2,
		PoolSupernetID: r.PoolSupernetID, TenantSupernetID: r.TenantSupernetID,
		Prefix: r.Prefix, AllocatedAt: r.AllocatedAt,
		AllocatedByUserID: r.AllocatedByUserID, Status: r.Status_2,
		ReturnRequestedAt:       r.ReturnRequestedAt,
		ReturnRequestedByUserID: r.ReturnRequestedByUserID,
		ReturnReason:            r.ReturnReason,
		ReturnedAt:              r.ReturnedAt,
		ReturnedByUserID:        r.ReturnedByUserID,
		ArinStatus:              r.ArinStatus,
		ArinNetHandle:           r.ArinNetHandle,
		ArinLastAttemptAt:       r.ArinLastAttemptAt,
		ArinLastError:           r.ArinLastError,
		ArinAttempts:            r.ArinAttempts,
		CreatedAt:               r.CreatedAt_2,
		UpdatedAt:               r.UpdatedAt_2,
	}
	return req, alloc
}

// loadApprovableRequest fetches the request and verifies that someone else
// made it and that it's still pending. No query changes the requester, so
// this holds until the write. Returns (request, true) on success or writes the appropriate
// error and returns (_, false).
func (h *Handler) loadApprovableRequest(
	r *http.Request, w http.ResponseWriter, p auth.Principal, requestID uuid.UUID,
) (dbq.LirRequest, bool) {
	existing, err := h.Q.GetLirRequest(r.Context(), requestID)
	if err != nil {
		mapErr(w, err, msgRequestNotFound)
		return dbq.LirRequest{}, false
	}
	if p.Is(existing.RequesterUserID) {
		httpx.Error(w, http.StatusForbidden, auth.MsgOwnRequest)
		return dbq.LirRequest{}, false
	}
	if existing.Status != "pending_approval" {
		httpx.Error(w, http.StatusConflict,
			"request is not in pending_approval; cannot approve")
		return dbq.LirRequest{}, false
	}
	return existing, true
}

// validatePoolForApproval fetches the chosen pool and validates that
// it's compatible with the request: enabled, family-match, and the
// requested prefix length is inside its bounds. Returns (pool, true)
// on success or writes the error and returns (_, false).
func (h *Handler) validatePoolForApproval(
	r *http.Request, w http.ResponseWriter, poolID uuid.UUID, existing dbq.LirRequest,
) (dbq.LirPool, bool) {
	pool, err := h.Q.GetLirPool(r.Context(), poolID)
	if err != nil {
		mapErr(w, err, msgPoolNotFound)
		return dbq.LirPool{}, false
	}
	if !pool.Enabled {
		httpx.Error(w, http.StatusConflict,
			"approved pool is disabled; enable it or pick another")
		return dbq.LirPool{}, false
	}
	if pool.IPFamily != existing.IPFamily {
		httpx.Error(w, http.StatusUnprocessableEntity,
			"pool family doesn't match request family")
		return dbq.LirPool{}, false
	}
	if existing.PrefixLength < pool.MinPrefixLength || existing.PrefixLength > pool.MaxPrefixLength {
		httpx.Error(w, http.StatusUnprocessableEntity,
			"requested prefix length is outside the pool's bounds")
		return dbq.LirPool{}, false
	}
	return pool, true
}

// resolveApprovedPoolID picks the final pool. Body override wins;
// nil body falls back to the request's pool preference; both nil
// is a 422 (engine has nothing to work with).
func resolveApprovedPoolID(w http.ResponseWriter, override *string, preference *uuid.UUID) (*uuid.UUID, bool) {
	if override != nil {
		id, ok := parseOptionalUUID(w, override, "approved_pool_id")
		if !ok {
			return nil, false
		}
		if id != nil {
			return id, true
		}
	}
	if preference != nil {
		return preference, true
	}
	httpx.Error(w, http.StatusUnprocessableEntity,
		"no pool to approve into: request had no pool_id and body had no override")
	return nil, false
}

// carveForApproval reads the pool's source supernets and the ranges
// taken in them, then walks the sources in order asking the carver for a
// free prefix at the requested size. Returns the source and the prefix, or
// a refusal when there is none.
func carveForApproval(ctx context.Context, q Querier, poolID uuid.UUID, prefixLen int) (uuid.UUID, string, error) {
	source, err := q.ListPoolSupernetsForCarve(ctx, poolID)
	if err != nil {
		return uuid.Nil, "", err
	}
	if len(source) == 0 {
		return uuid.Nil, "", &refusal{http.StatusConflict,
			"pool has no source supernets; attach one before approving"}
	}
	allocated, err := q.ListAllocatedPrefixesInPool(ctx, poolID)
	if err != nil {
		return uuid.Nil, "", err
	}
	// Bucket the taken prefixes by source supernet. The query lists a
	// prefix under every source it overlaps, so the carver only needs
	// the bucket of the source it's iterating.
	occupied := map[uuid.UUID][]netip.Prefix{}
	for _, a := range allocated {
		p, err := netip.ParsePrefix(a.Prefix)
		if err != nil {
			continue
		}
		occupied[a.PoolSupernetID] = append(occupied[a.PoolSupernetID], p)
	}
	for _, src := range source {
		parent, err := netip.ParsePrefix(src.Prefix)
		if err != nil {
			continue
		}
		if got, ok := findFirstFreePrefix(parent, prefixLen, occupied[src.ID]); ok {
			return src.ID, got, nil
		}
	}
	return uuid.Nil, "", &refusal{http.StatusConflict,
		"pool exhausted: no free range at the requested prefix length"}
}

// ---- reject ----

type rejectReq struct {
	Reason string `json:"reason"`
}

func (h *Handler) rejectRequest(w http.ResponseWriter, r *http.Request) {
	p, ok := mayDecide(w, r, capRequestsReject)
	if !ok {
		return
	}
	requestID, ok := parseUUIDParam(w, r, "id")
	if !ok {
		return
	}
	var body rejectReq
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Reason == "" {
		httpx.Error(w, http.StatusUnprocessableEntity, "reason is required")
		return
	}
	existing, err := h.Q.GetLirRequest(r.Context(), requestID)
	if err != nil {
		mapErr(w, err, msgRequestNotFound)
		return
	}
	if existing.Status != "pending_approval" {
		httpx.Error(w, http.StatusConflict,
			"request is not in pending_approval; cannot reject")
		return
	}
	out, err := h.Q.RejectLirRequest(r.Context(), dbq.RejectLirRequestParams{
		ID:              requestID,
		DecidedByUserID: p.Subject,
		Reason:          body.Reason,
	})
	if err != nil {
		status, msg := httpx.Mapped(err)
		if status == http.StatusNotFound {
			httpx.Error(w, http.StatusConflict,
				"request raced out of pending_approval; re-fetch and retry")
			return
		}
		httpx.Error(w, status, msg)
		return
	}
	audit.Record(r.Context(), h.Audit, nil, audit.Event{
		Action: "lir.request.reject", TargetType: "lir_request",
		TargetID: requestID.String(),
		Metadata: map[string]any{"reason": body.Reason},
	})
	httpx.JSON(w, http.StatusOK, out)
}
