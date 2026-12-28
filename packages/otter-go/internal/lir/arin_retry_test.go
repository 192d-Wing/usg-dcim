// Tests for POST /lir/allocations/{id}/arin/retry — the manual
// reset endpoint operators hit after a permanently-failed ARIN job.
package lir

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
)

func TestArinRetry_ResetsFailedJob(t *testing.T) {
	f := newFake()
	allocID := uuid.New()
	orgID := uuid.New()
	errMsg := "transient: timeout"
	f.allocations = map[uuid.UUID]dbq.LirAllocation{
		allocID: {
			ID: allocID, OrganizationID: orgID,
			ArinStatus: "failed", ArinAttempts: 5, ArinLastError: &errMsg,
		},
	}
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/allocations/"+allocID.String()+"/arin/retry", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d body=%s", rec.Code, rec.Body.String())
	}
	after := f.allocations[allocID]
	if after.ArinStatus != "pending" {
		t.Errorf("status not flipped to pending: %s", after.ArinStatus)
	}
	if after.ArinAttempts != 0 {
		t.Errorf("attempts not zeroed: %d", after.ArinAttempts)
	}
	if after.ArinLastError != nil {
		t.Errorf("last_error not cleared: %v", after.ArinLastError)
	}
}

func TestArinRetry_NotFound(t *testing.T) {
	rec := do(t, mountWith(newFake(), globalPrincipal()),
		"POST", "/lir/allocations/"+uuid.New().String()+"/arin/retry", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("got %d", rec.Code)
	}
}

func TestArinRetry_RegisteredIs409(t *testing.T) {
	f := newFake()
	allocID := uuid.New()
	handle := "NET-OK-1"
	f.allocations = map[uuid.UUID]dbq.LirAllocation{
		allocID: {
			ID: allocID, OrganizationID: uuid.New(),
			ArinStatus: "registered", ArinNetHandle: &handle,
		},
	}
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/allocations/"+allocID.String()+"/arin/retry", nil)
	if rec.Code != http.StatusConflict {
		t.Errorf("registered should be 409, got %d", rec.Code)
	}
}

func TestArinRetry_PendingIs409(t *testing.T) {
	// Already pending → retrying is racy. Conflict.
	f := newFake()
	allocID := uuid.New()
	f.allocations = map[uuid.UUID]dbq.LirAllocation{
		allocID: {ID: allocID, OrganizationID: uuid.New(), ArinStatus: "pending"},
	}
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/allocations/"+allocID.String()+"/arin/retry", nil)
	if rec.Code != http.StatusConflict {
		t.Errorf("got %d", rec.Code)
	}
}

func TestArinRetry_OutOfScopeIs404(t *testing.T) {
	f := newFake()
	allocID := uuid.New()
	f.allocations = map[uuid.UUID]dbq.LirAllocation{
		allocID: {
			ID: allocID, OrganizationID: uuid.New(),
			ArinStatus: "failed", ArinAttempts: 5,
		},
	}
	rec := do(t, mountWith(f, orgScopedPrincipal(uuid.New())),
		"POST", "/lir/allocations/"+allocID.String()+"/arin/retry", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("got %d", rec.Code)
	}
}

// Pin the post-review fix that ResetArinJobForRetry routes by the
// allocation's direction (inferred from arin_net_handle). A
// previously-registered allocation that failed during the remove
// direction must reset to 'removing' so the remove-claim query
// picks it up. The earlier shape always wrote 'pending' which
// orphaned the row — submit-claim refused it (net_handle non-null),
// remove-claim refused it (status not 'removing'/'failed').
func TestArinRetry_RemoveDirectionResetsToRemoving(t *testing.T) {
	f := newFake()
	allocID := uuid.New()
	handle := "NET-OK-1"
	errMsg := "transient: timeout during delete"
	f.allocations = map[uuid.UUID]dbq.LirAllocation{
		allocID: {
			ID:             allocID,
			OrganizationID: uuid.New(),
			ArinStatus:     "failed",
			ArinAttempts:   5,
			ArinNetHandle:  &handle,
			ArinLastError:  &errMsg,
		},
	}
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/allocations/"+allocID.String()+"/arin/retry", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d body=%s", rec.Code, rec.Body.String())
	}
	after := f.allocations[allocID]
	if after.ArinStatus != "removing" {
		t.Errorf("remove-direction reset should flip to 'removing', got %q", after.ArinStatus)
	}
	if after.ArinAttempts != 0 {
		t.Errorf("attempts should reset to 0, got %d", after.ArinAttempts)
	}
	if after.ArinNetHandle == nil || *after.ArinNetHandle != handle {
		t.Errorf("net_handle must NOT be cleared (deassignment still targets it), got %+v", after.ArinNetHandle)
	}
}

func TestArinRetry_NoneStatusAlsoResets(t *testing.T) {
	// arin_status='none' covers pools with no ARIN handle. The retry
	// endpoint still accepts it — flipping to 'pending' lets the
	// worker pick it up if the pool was later wired with a handle.
	f := newFake()
	allocID := uuid.New()
	f.allocations = map[uuid.UUID]dbq.LirAllocation{
		allocID: {ID: allocID, OrganizationID: uuid.New(), ArinStatus: "none"},
	}
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/allocations/"+allocID.String()+"/arin/retry", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d body=%s", rec.Code, rec.Body.String())
	}
	if f.allocations[allocID].ArinStatus != "pending" {
		t.Errorf("status not flipped: %s", f.allocations[allocID].ArinStatus)
	}
}

// The worker can finish an attempt between the handler's read and the
// reset. Whatever it recorded must survive, above all a hold that says
// to check ARIN first.
func TestArinRetry_ChangedSinceReadIs409(t *testing.T) {
	held := "check ARIN before retrying"
	now := time.Now()
	handle := "NET-OK-1"
	for name, change := range map[string]func(*dbq.LirAllocation){
		"held":            func(a *dbq.LirAllocation) { a.ArinAttempts, a.ArinLastError = 5, &held },
		"attempted again": func(a *dbq.LirAllocation) { a.ArinLastAttemptAt = &now },
		"handle recorded": func(a *dbq.LirAllocation) { a.ArinNetHandle = &handle },
		"registered":      func(a *dbq.LirAllocation) { a.ArinStatus = "registered" },
		"returned":        func(a *dbq.LirAllocation) { a.Status = "returned" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			id := uuid.New()
			before := now.Add(-time.Hour)
			row := dbq.LirAllocation{ID: id, OrganizationID: uuid.New(), Status: "active",
				ArinStatus: "failed", ArinAttempts: 1, ArinLastAttemptAt: &before}
			f.allocations = map[uuid.UUID]dbq.LirAllocation{id: row}
			change(&row)
			f.beforeReset = func() { f.allocations[id] = row }
			rec := do(t, mountWith(f, globalPrincipal()), "POST", "/lir/allocations/"+id.String()+"/arin/retry", nil)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "changed") {
				t.Errorf("got %d body=%s, want 409", rec.Code, rec.Body.String())
			}
			if !reflect.DeepEqual(f.allocations[id], row) {
				t.Errorf("row was reset: %+v", f.allocations[id])
			}
		})
	}
}

func TestArinRetry_ReturnedAllocation(t *testing.T) {
	handle := "NET-OK-1"
	for name, tc := range map[string]struct {
		handle *string
		code   int
	}{
		"never registered": {nil, http.StatusConflict},
		"removal failed":   {&handle, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			id := uuid.New()
			f.allocations = map[uuid.UUID]dbq.LirAllocation{id: {
				ID: id, OrganizationID: uuid.New(), Status: "returned",
				ArinStatus: "failed", ArinAttempts: 5, ArinNetHandle: tc.handle,
			}}
			rec := do(t, mountWith(f, globalPrincipal()), "POST", "/lir/allocations/"+id.String()+"/arin/retry", nil)
			if rec.Code != tc.code {
				t.Errorf("got %d body=%s, want %d", rec.Code, rec.Body.String(), tc.code)
			}
		})
	}
}
