// Tests for phase 4 — approval engine + reject + allocation reads +
// the carver. The fake querier records the ApproveLirRequest params
// so each scenario can assert what the CTE *would* have done; the
// carver itself runs for real against in-memory pool supernets.
package lir

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

// ---- carver unit tests ----

func TestCarver_FirstFitLowest(t *testing.T) {
	parent := netip.MustParsePrefix("10.0.0.0/16")
	got, ok := findFirstFreePrefix(parent, 24, nil)
	if !ok || got != "10.0.0.0/24" {
		t.Errorf("expected 10.0.0.0/24, got %s ok=%v", got, ok)
	}
}

func TestCarver_SkipsOverlap(t *testing.T) {
	parent := netip.MustParsePrefix("10.0.0.0/16")
	occupied := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/24"),
		netip.MustParsePrefix("10.0.1.0/24"),
	}
	got, ok := findFirstFreePrefix(parent, 24, occupied)
	if !ok || got != "10.0.2.0/24" {
		t.Errorf("expected 10.0.2.0/24, got %s ok=%v", got, ok)
	}
}

func TestCarver_ExhaustionReturnsFalse(t *testing.T) {
	parent := netip.MustParsePrefix("10.0.0.0/24")
	occupied := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")}
	_, ok := findFirstFreePrefix(parent, 25, occupied)
	if ok {
		t.Error("fully-occupied parent should not yield a free prefix")
	}
}

func TestCarver_SizeSmallerThanParentIsInvalid(t *testing.T) {
	parent := netip.MustParsePrefix("10.0.0.0/24")
	_, ok := findFirstFreePrefix(parent, 16, nil)
	if ok {
		t.Error("size shallower than parent should fail")
	}
}

func TestCarver_HandlesV6(t *testing.T) {
	parent := netip.MustParsePrefix("2001:db8::/32")
	got, ok := findFirstFreePrefix(parent, 48, nil)
	if !ok || !strings.HasPrefix(got, "2001:db8") || !strings.HasSuffix(got, "/48") {
		t.Errorf("v6 carve expected 2001:db8*/48, got %s ok=%v", got, ok)
	}
}

// ---- fake querier additions for phase 4 ----

func (f *fakeQ) LockLirApprovals(context.Context) error {
	f.approvalSteps = append(f.approvalSteps, "lock")
	return f.lockErr
}

func (f *fakeQ) GetLandingFabric(_ context.Context, _ string) (dbq.GetLandingFabricRow, error) {
	f.approvalSteps = append(f.approvalSteps, "landing")
	if f.landing != nil {
		return *f.landing, nil
	}
	return dbq.GetLandingFabricRow{}, pgx.ErrNoRows
}

func (f *fakeQ) ListPoolSupernetsForCarve(_ context.Context, poolID uuid.UUID) ([]dbq.ListPoolSupernetsForCarveRow, error) {
	f.approvalSteps = append(f.approvalSteps, "sources")
	return f.carveSources[poolID], nil
}

func (f *fakeQ) ListAllocatedPrefixesInPool(_ context.Context, poolID uuid.UUID) ([]dbq.ListAllocatedPrefixesInPoolRow, error) {
	f.approvalSteps = append(f.approvalSteps, "taken")
	return f.carveAllocated[poolID], nil
}

func (f *fakeQ) ApproveLirRequest(_ context.Context, a dbq.ApproveLirRequestParams) (dbq.ApproveLirRequestRow, error) {
	f.approvalSteps = append(f.approvalSteps, "approve")
	f.approveCalled = &a
	if f.approveErr != nil {
		return dbq.ApproveLirRequestRow{}, f.approveErr
	}
	// Honor the "stale-pending" simulation: when the test set the
	// request to a non-pending status, the CTE's RETURNING comes
	// back empty.
	if r, ok := f.requests[a.RequestID]; ok && r.Status != "pending_approval" {
		return dbq.ApproveLirRequestRow{}, pgx.ErrNoRows
	}
	allocID := uuid.New()
	tenantSupernetID := uuid.New()
	if f.requests == nil {
		f.requests = map[uuid.UUID]dbq.LirRequest{}
	}
	if r, ok := f.requests[a.RequestID]; ok {
		r.Status = "approved"
		r.ApprovedPoolID = &a.ApprovedPoolID
		r.DecisionNotes = a.DecisionNotes
		decidedBy := a.DecidedByUserID
		r.DecidedByUserID = &decidedBy
		f.requests[a.RequestID] = r
	}
	if f.allocations == nil {
		f.allocations = map[uuid.UUID]dbq.LirAllocation{}
	}
	alloc := dbq.LirAllocation{
		ID: allocID, RequestID: a.RequestID,
		OrganizationID: a.OrganizationID, PoolID: a.ApprovedPoolID,
		PoolSupernetID: a.PoolSupernetID, TenantSupernetID: tenantSupernetID,
		Prefix: a.Prefix, AllocatedByUserID: a.DecidedByUserID,
		Status: "active", ArinStatus: a.ArinInitialStatus,
	}
	f.allocations[allocID] = alloc
	// Return the post-update rows the CTE would have produced; the
	// handler splits the flat row back into request + allocation
	// (splitApprovalRow) rather than re-fetching.
	return approvalRowFrom(f.requests[a.RequestID], alloc), nil
}

// approvalRowFrom composes the flat ApproveLirRequestRow the CTE's
// RETURNING produces — the exact inverse of splitApprovalRow in
// approval.go (request fields first, allocation fields with _2
// suffixes on the colliding names).
func approvalRowFrom(req dbq.LirRequest, alloc dbq.LirAllocation) dbq.ApproveLirRequestRow {
	return dbq.ApproveLirRequestRow{
		ID: req.ID, OrganizationID: req.OrganizationID,
		RequesterUserID: req.RequesterUserID, PoolID: req.PoolID,
		SiteID: req.SiteID, IPFamily: req.IPFamily,
		PrefixLength: req.PrefixLength, Purpose: req.Purpose,
		Classification: req.Classification, Justification: req.Justification,
		Status: req.Status, SubmittedAt: req.SubmittedAt,
		DecidedAt: req.DecidedAt, DecidedByUserID: req.DecidedByUserID,
		DecisionNotes: req.DecisionNotes, ApprovedPoolID: req.ApprovedPoolID,
		CreatedAt: req.CreatedAt, UpdatedAt: req.UpdatedAt,

		ID_2: alloc.ID, RequestID: alloc.RequestID,
		OrganizationID_2: alloc.OrganizationID, PoolID_2: alloc.PoolID,
		PoolSupernetID: alloc.PoolSupernetID, TenantSupernetID: alloc.TenantSupernetID,
		Prefix: alloc.Prefix, AllocatedAt: alloc.AllocatedAt,
		AllocatedByUserID: alloc.AllocatedByUserID, Status_2: alloc.Status,
		ReturnRequestedAt:       alloc.ReturnRequestedAt,
		ReturnRequestedByUserID: alloc.ReturnRequestedByUserID,
		ReturnReason:            alloc.ReturnReason,
		ReturnedAt:              alloc.ReturnedAt,
		ReturnedByUserID:        alloc.ReturnedByUserID,
		ArinStatus:              alloc.ArinStatus,
		ArinNetHandle:           alloc.ArinNetHandle,
		ArinLastAttemptAt:       alloc.ArinLastAttemptAt,
		ArinLastError:           alloc.ArinLastError,
		ArinAttempts:            alloc.ArinAttempts,
		CreatedAt_2:             alloc.CreatedAt,
		UpdatedAt_2:             alloc.UpdatedAt,
	}
}

func (f *fakeQ) RejectLirRequest(_ context.Context, a dbq.RejectLirRequestParams) (dbq.LirRequest, error) {
	r, ok := f.requests[a.ID]
	if !ok || r.Status != "pending_approval" {
		return dbq.LirRequest{}, pgx.ErrNoRows
	}
	r.Status = "rejected"
	notes := a.Reason
	r.DecisionNotes = &notes
	decidedBy := a.DecidedByUserID
	r.DecidedByUserID = &decidedBy
	f.requests[a.ID] = r
	return r, nil
}

func (f *fakeQ) GetLirAllocation(_ context.Context, id uuid.UUID) (dbq.GetLirAllocationRow, error) {
	if a, ok := f.allocations[id]; ok {
		// Field-identical structs — direct conversion.
		return dbq.GetLirAllocationRow(a), nil
	}
	return dbq.GetLirAllocationRow{}, pgx.ErrNoRows
}

func (f *fakeQ) ListLirAllocations(_ context.Context, p dbq.ListLirAllocationsParams) ([]dbq.ListLirAllocationsRow, error) {
	out := []dbq.ListLirAllocationsRow{}
	for _, a := range f.allocations {
		if !inOrgFilter(a.OrganizationID, p.ScopeOrgIds) {
			continue
		}
		if p.StatusFilter != nil && a.Status != *p.StatusFilter {
			continue
		}
		out = append(out, dbq.ListLirAllocationsRow(a))
	}
	return out, nil
}

func (f *fakeQ) CountLirAllocations(_ context.Context, p dbq.CountLirAllocationsParams) (int64, error) {
	var n int64
	for _, a := range f.allocations {
		if !inOrgFilter(a.OrganizationID, p.ScopeOrgIds) {
			continue
		}
		if p.StatusFilter != nil && a.Status != *p.StatusFilter {
			continue
		}
		n++
	}
	return n, nil
}

// ---- approve harness helpers ----

func setupApproveScenario(t *testing.T) (*fakeQ, uuid.UUID, uuid.UUID) {
	t.Helper()
	f := newFake()
	// Pool: v4, /20..29, enabled.
	poolID := uuid.New()
	f.pools[poolID] = dbq.LirPool{
		ID: poolID, IPFamily: 4, Enabled: true,
		MinPrefixLength: 20, MaxPrefixLength: 29,
	}
	// One source supernet: 10.0.0.0/16. Plenty of room.
	srcID := uuid.New()
	f.carveSources = map[uuid.UUID][]dbq.ListPoolSupernetsForCarveRow{
		poolID: {{ID: srcID, Prefix: "10.0.0.0/16"}},
	}
	f.carveAllocated = map[uuid.UUID][]dbq.ListAllocatedPrefixesInPoolRow{}
	// Landing fabric available.
	f.landing = &dbq.GetLandingFabricRow{
		FabricID: uuid.New(), DefaultVrfID: uuid.New(),
	}
	// Pending request asking for /24.
	reqID := uuid.New()
	orgID := uuid.New()
	f.requests = map[uuid.UUID]dbq.LirRequest{
		reqID: {
			ID: reqID, OrganizationID: orgID,
			RequesterUserID: uuid.New(), PoolID: &poolID,
			IPFamily: 4, PrefixLength: 24,
			Justification: "lab", Status: "pending_approval",
		},
	}
	return f, reqID, poolID
}

// ---- approve ----

func TestApprove_OK(t *testing.T) {
	f, reqID, poolID := setupApproveScenario(t)
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d body=%s", rec.Code, rec.Body.String())
	}
	if f.approveCalled == nil {
		t.Fatal("CTE call not recorded")
	}
	if f.approveCalled.Prefix != "10.0.0.0/24" {
		t.Errorf("first-fit should pick 10.0.0.0/24, got %s", f.approveCalled.Prefix)
	}
	if f.approveCalled.ApprovedPoolID != poolID {
		t.Errorf("approved_pool_id mismatch: %s vs %s", f.approveCalled.ApprovedPoolID, poolID)
	}
	if f.approveCalled.ArinInitialStatus != "none" {
		t.Errorf("no ARIN handle on pool → arin_initial should be 'none', got %s",
			f.approveCalled.ArinInitialStatus)
	}
	var body approveResponse
	_ = json.NewDecoder(rec.Body).Decode(&body)
	if body.Request.Status != "approved" {
		t.Errorf("response request status: %s", body.Request.Status)
	}
}

func TestApprove_ArinInitialPendingWhenPoolHasHandle(t *testing.T) {
	f, reqID, poolID := setupApproveScenario(t)
	handle := "NET-198-51-100-0-1"
	p := f.pools[poolID]
	p.ArinParentNetHandle = &handle
	f.pools[poolID] = p
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d body=%s", rec.Code, rec.Body.String())
	}
	if f.approveCalled.ArinInitialStatus != "pending" {
		t.Errorf("expected arin_initial=pending, got %s", f.approveCalled.ArinInitialStatus)
	}
}

func TestApprove_RejectsNonPending(t *testing.T) {
	f, reqID, _ := setupApproveScenario(t)
	req := f.requests[reqID]
	req.Status = "approved"
	f.requests[reqID] = req
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", nil)
	if rec.Code != http.StatusConflict {
		t.Errorf("got %d", rec.Code)
	}
}

func TestApprove_RejectsFamilyMismatch(t *testing.T) {
	f, reqID, poolID := setupApproveScenario(t)
	// Flip pool to v6 — request is v4.
	p := f.pools[poolID]
	p.IPFamily = 6
	f.pools[poolID] = p
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("got %d", rec.Code)
	}
}

func TestApprove_RejectsPrefixOutsidePoolBounds(t *testing.T) {
	f, reqID, poolID := setupApproveScenario(t)
	// Tighten the pool bounds so the request's /24 is out of range.
	p := f.pools[poolID]
	p.MinPrefixLength = 26
	p.MaxPrefixLength = 29
	f.pools[poolID] = p
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("got %d", rec.Code)
	}
}

func TestApprove_RejectsDisabledPool(t *testing.T) {
	f, reqID, poolID := setupApproveScenario(t)
	p := f.pools[poolID]
	p.Enabled = false
	f.pools[poolID] = p
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", nil)
	if rec.Code != http.StatusConflict {
		t.Errorf("got %d", rec.Code)
	}
}

func TestApprove_PoolWithNoSourceSupernets(t *testing.T) {
	f, reqID, poolID := setupApproveScenario(t)
	f.carveSources[poolID] = nil
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", nil)
	if rec.Code != http.StatusConflict {
		t.Errorf("got %d", rec.Code)
	}
}

func TestApprove_ExhaustedPool(t *testing.T) {
	f, reqID, poolID := setupApproveScenario(t)
	// Fill the /16 with a single /16 allocation so no /24 fits.
	src := f.carveSources[poolID][0]
	f.carveAllocated[poolID] = []dbq.ListAllocatedPrefixesInPoolRow{
		{PoolSupernetID: src.ID, Prefix: "10.0.0.0/16"},
	}
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", nil)
	if rec.Code != http.StatusConflict {
		t.Errorf("got %d", rec.Code)
	}
}

func TestApprove_CarverSkipsExistingAllocations(t *testing.T) {
	f, reqID, poolID := setupApproveScenario(t)
	src := f.carveSources[poolID][0]
	// First /24 already used → carver should pick the next.
	f.carveAllocated[poolID] = []dbq.ListAllocatedPrefixesInPoolRow{
		{PoolSupernetID: src.ID, Prefix: "10.0.0.0/24"},
	}
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d body=%s", rec.Code, rec.Body.String())
	}
	if f.approveCalled.Prefix != "10.0.1.0/24" {
		t.Errorf("expected 10.0.1.0/24, got %s", f.approveCalled.Prefix)
	}
}

func TestApprove_NoLandingFabric_Returns500(t *testing.T) {
	f, reqID, _ := setupApproveScenario(t)
	f.landing = nil
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("got %d", rec.Code)
	}
}

func TestApprove_PoolOverride(t *testing.T) {
	f, reqID, _ := setupApproveScenario(t)
	overridePoolID := uuid.New()
	f.pools[overridePoolID] = dbq.LirPool{
		ID: overridePoolID, IPFamily: 4, Enabled: true,
		MinPrefixLength: 20, MaxPrefixLength: 29,
	}
	overrideSrcID := uuid.New()
	f.carveSources[overridePoolID] = []dbq.ListPoolSupernetsForCarveRow{
		{ID: overrideSrcID, Prefix: "172.16.0.0/16"},
	}
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", map[string]any{
			"approved_pool_id": overridePoolID.String(),
		})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d body=%s", rec.Code, rec.Body.String())
	}
	if f.approveCalled.ApprovedPoolID != overridePoolID {
		t.Errorf("override not honored: %s", f.approveCalled.ApprovedPoolID)
	}
	if f.approveCalled.Prefix != "172.16.0.0/24" {
		t.Errorf("expected override-pool carve, got %s", f.approveCalled.Prefix)
	}
}

func TestApprove_NoPoolPreferenceNorOverride_Is422(t *testing.T) {
	f, reqID, _ := setupApproveScenario(t)
	req := f.requests[reqID]
	req.PoolID = nil
	f.requests[reqID] = req
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("got %d", rec.Code)
	}
}

// onceWriter counts the answers written to it.
type onceWriter struct {
	*httptest.ResponseRecorder
	headers int
}

func (w *onceWriter) WriteHeader(code int) { w.headers++; w.ResponseRecorder.WriteHeader(code) }

// noConnection is a pool that cannot start a transaction.
type noConnection struct{ err error }

func (p noConnection) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) { return nil, p.err }

// Every failure gives one answer and no audit row, and the range is looked
// for only once the lock is held.
func TestApprove_FailureAnswersOnce(t *testing.T) {
	boom := errors.New("connection lost")
	all := []string{"lock", "sources", "taken", "landing", "approve"}
	for name, tc := range map[string]struct {
		change func(f *fakeQ, h *Handler, pool uuid.UUID)
		code   int
		detail string
		steps  []string
	}{
		"none":       {func(*fakeQ, *Handler, uuid.UUID) {}, 200, "", all},
		"lock":       {func(f *fakeQ, _ *Handler, _ uuid.UUID) { f.lockErr = boom }, 500, "internal error", all[:1]},
		"no sources": {func(f *fakeQ, _ *Handler, p uuid.UUID) { f.carveSources[p] = nil }, 409, "pool has no source supernets; attach one before approving", all[:2]},
		"exhausted": {func(f *fakeQ, _ *Handler, p uuid.UUID) {
			f.carveAllocated[p] = []dbq.ListAllocatedPrefixesInPoolRow{{PoolSupernetID: f.carveSources[p][0].ID, Prefix: "10.0.0.0/16"}}
		}, 409, "pool exhausted: no free range at the requested prefix length", all[:3]},
		"no landing fabric": {func(f *fakeQ, _ *Handler, _ uuid.UUID) { f.landing = nil }, 500, "landing fabric not found; deployment is missing migration 0065 seed", all[:4]},
		"lost race":         {func(f *fakeQ, _ *Handler, _ uuid.UUID) { f.approveErr = pgx.ErrNoRows }, 409, "request raced out of pending_approval; re-fetch and retry", all},
		"approve":           {func(f *fakeQ, _ *Handler, _ uuid.UUID) { f.approveErr = boom }, 500, "internal error", all},
		// Nothing of the approval runs outside the transaction.
		"no transaction": {func(_ *fakeQ, h *Handler, _ uuid.UUID) { h.Pool = noConnection{boom} }, 500, "internal error", nil},
	} {
		t.Run(name, func(t *testing.T) {
			f, reqID, poolID := setupApproveScenario(t)
			h := &Handler{Q: f, Audit: f}
			tc.change(f, h, poolID)
			r := chi.NewRouter()
			h.Mount(r)
			req := httptest.NewRequest("POST", "/lir/requests/"+reqID.String()+"/approve", nil)
			w := &onceWriter{ResponseRecorder: httptest.NewRecorder()}
			r.ServeHTTP(w, req.WithContext(auth.WithPrincipal(req.Context(), globalPrincipal())))
			if w.Code != tc.code || w.headers != 1 {
				t.Errorf("%d %s, %d headers written; want %d, once", w.Code, w.Body, w.headers, tc.code)
			}
			if tc.detail != "" && strings.TrimSpace(w.Body.String()) != `{"detail":"`+tc.detail+`"}` {
				t.Errorf("body %s, want %q", w.Body, tc.detail)
			}
			if !slices.Equal(f.approvalSteps, tc.steps) {
				t.Errorf("steps %v, want %v", f.approvalSteps, tc.steps)
			}
			if want := map[bool]int{true: 1}[tc.code == 200]; len(f.audit) != want {
				t.Errorf("%d audit rows, want %d", len(f.audit), want)
			}
		})
	}
}

// ---- reject ----

func TestReject_OK(t *testing.T) {
	f, reqID, _ := setupApproveScenario(t)
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/reject",
		map[string]any{"reason": "no business need"})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d body=%s", rec.Code, rec.Body.String())
	}
	if f.requests[reqID].Status != "rejected" {
		t.Errorf("status not rejected: %s", f.requests[reqID].Status)
	}
}

func TestReject_RequiresReason(t *testing.T) {
	f, reqID, _ := setupApproveScenario(t)
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/reject", map[string]any{"reason": ""})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("got %d", rec.Code)
	}
}

func TestReject_NonPendingIs409(t *testing.T) {
	f, reqID, _ := setupApproveScenario(t)
	r := f.requests[reqID]
	r.Status = "approved"
	f.requests[reqID] = r
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/reject",
		map[string]any{"reason": "stale"})
	if rec.Code != http.StatusConflict {
		t.Errorf("got %d", rec.Code)
	}
}

// ---- allocation reads ----

func TestListAllocations_GlobalSeesAll(t *testing.T) {
	f, reqID, _ := setupApproveScenario(t)
	// Approve to populate the allocation.
	do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", nil)
	rec := do(t, mountWith(f, globalPrincipal()),
		"GET", "/lir/allocations/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	var body listAllocationsResponse
	_ = json.NewDecoder(rec.Body).Decode(&body)
	if body.Total != 1 {
		t.Errorf("expected 1 allocation, got %d", body.Total)
	}
}

func TestListAllocations_OrgScopeFiltersDown(t *testing.T) {
	f, reqID, _ := setupApproveScenario(t)
	orgID := f.requests[reqID].OrganizationID
	do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", nil)
	// Principal scoped to a different org sees nothing.
	rec := do(t, mountWith(f, orgScopedPrincipal(uuid.New())),
		"GET", "/lir/allocations/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	var body listAllocationsResponse
	_ = json.NewDecoder(rec.Body).Decode(&body)
	if body.Total != 0 {
		t.Errorf("scope filter failed; expected 0, got %d", body.Total)
	}
	// Scoped to the right org → 1.
	rec = do(t, mountWith(f, orgScopedPrincipal(orgID)),
		"GET", "/lir/allocations/", nil)
	_ = json.NewDecoder(rec.Body).Decode(&body)
	if body.Total != 1 {
		t.Errorf("expected 1 in-scope, got %d", body.Total)
	}
}

func TestGetAllocation_OutOfScopeIs404(t *testing.T) {
	f, reqID, _ := setupApproveScenario(t)
	do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/requests/"+reqID.String()+"/approve", nil)
	var allocID uuid.UUID
	for id := range f.allocations {
		allocID = id
	}
	rec := do(t, mountWith(f, orgScopedPrincipal(uuid.New())),
		"GET", "/lir/allocations/"+allocID.String(), nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("got %d", rec.Code)
	}
}

func TestGetAllocation_NotFound(t *testing.T) {
	rec := do(t, mountWith(newFake(), globalPrincipal()),
		"GET", "/lir/allocations/"+uuid.New().String(), nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("got %d", rec.Code)
	}
}

// Nobody approves a request they made. Rejecting it is allowed, as
// cancelling is.
func TestApprove_OwnRequest(t *testing.T) {
	me := globalPrincipal()
	me.Subject = uuid.New()
	nobody := globalPrincipal()
	nobody.Subject = uuid.Nil
	const refused = `{"detail":"you made this request; another person must approve it"}`
	for _, tc := range []struct {
		name      string
		caller    auth.Principal
		requester uuid.UUID
		status    string
		action    string
		want      int
	}{
		{"own", me, me.Subject, "pending_approval", "approve", 403},
		{"own, already decided", me, me.Subject, "approved", "approve", 403},
		{"another person's", me, uuid.New(), "pending_approval", "approve", 200},
		{"no requester", me, uuid.Nil, "pending_approval", "approve", 200},
		{"no requester, no caller ID", nobody, uuid.Nil, "pending_approval", "approve", 200},
		{"reject own", me, me.Subject, "pending_approval", "reject", 200},
	} {
		f, id, _ := setupApproveScenario(t)
		req := f.requests[id]
		req.RequesterUserID, req.Status = tc.requester, tc.status
		f.requests[id] = req
		rec := do(t, mountWith(f, tc.caller), "POST", "/lir/requests/"+id.String()+"/"+tc.action, map[string]any{"reason": "x"})
		if rec.Code != tc.want || tc.want == 403 && strings.TrimSpace(rec.Body.String()) != refused {
			t.Errorf("%s: %d %s, want %d", tc.name, rec.Code, rec.Body, tc.want)
		}
		if called := f.approveCalled != nil; called != (tc.want == 200 && tc.action == "approve") {
			t.Errorf("%s: written = %v", tc.name, called)
		}
	}
}
