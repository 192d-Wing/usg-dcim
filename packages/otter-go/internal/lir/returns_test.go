// Tests for the return lifecycle endpoints:
//
//	POST /allocations/{id}/return-request  (tenant)
//	POST /allocations/{id}/return-confirm  (NIC)
//
// Exercises the state-machine guards on both sides, the org-scope
// 404-not-403 posture, and the arin_status='registered' →
// 'removing' co-promotion that confirm performs.
package lir

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
)

// ---- shared fixture ----

func setupReturnScenario(t *testing.T, status, arinStatus string) (*fakeQ, uuid.UUID, uuid.UUID) {
	t.Helper()
	f := newFake()
	allocID := uuid.New()
	orgID := uuid.New()
	a := dbq.LirAllocation{
		ID: allocID, OrganizationID: orgID,
		Status:     status,
		ArinStatus: arinStatus,
	}
	if arinStatus == "registered" {
		h := "NET-OK-1"
		a.ArinNetHandle = &h
	}
	f.allocations = map[uuid.UUID]dbq.LirAllocation{allocID: a}
	return f, allocID, orgID
}

// ---- return-request ----

func TestReturnRequest_OK(t *testing.T) {
	f, allocID, _ := setupReturnScenario(t, "active", "registered")
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/allocations/"+allocID.String()+"/return-request",
		map[string]any{"reason": "decommissioning the lab"})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d body=%s", rec.Code, rec.Body.String())
	}
	if f.allocations[allocID].Status != "return_requested" {
		t.Errorf("status not flipped: %s", f.allocations[allocID].Status)
	}
}

func TestReturnRequest_RequiresReason(t *testing.T) {
	f, allocID, _ := setupReturnScenario(t, "active", "registered")
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/allocations/"+allocID.String()+"/return-request",
		map[string]any{"reason": ""})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("got %d", rec.Code)
	}
}

func TestReturnRequest_NotActiveIs409(t *testing.T) {
	f, allocID, _ := setupReturnScenario(t, "return_requested", "registered")
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/allocations/"+allocID.String()+"/return-request",
		map[string]any{"reason": "x"})
	if rec.Code != http.StatusConflict {
		t.Errorf("got %d", rec.Code)
	}
}

func TestReturnRequest_NotFound(t *testing.T) {
	rec := do(t, mountWith(newFake(), globalPrincipal()),
		"POST", "/lir/allocations/"+uuid.New().String()+"/return-request",
		map[string]any{"reason": "x"})
	if rec.Code != http.StatusNotFound {
		t.Errorf("got %d", rec.Code)
	}
}

func TestReturnRequest_OutOfScopeIs404(t *testing.T) {
	f, allocID, _ := setupReturnScenario(t, "active", "registered")
	rec := do(t, mountWith(f, orgScopedPrincipal(uuid.New())),
		"POST", "/lir/allocations/"+allocID.String()+"/return-request",
		map[string]any{"reason": "x"})
	if rec.Code != http.StatusNotFound {
		t.Errorf("got %d", rec.Code)
	}
}

// ---- return-confirm ----

func TestReturnConfirm_OK_PromotesRegisteredToRemoving(t *testing.T) {
	f, allocID, _ := setupReturnScenario(t, "return_requested", "registered")
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/allocations/"+allocID.String()+"/return-confirm", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d body=%s", rec.Code, rec.Body.String())
	}
	after := f.allocations[allocID]
	if after.Status != "returned" {
		t.Errorf("status not flipped: %s", after.Status)
	}
	if after.ArinStatus != "removing" {
		t.Errorf("arin_status should co-promote to 'removing', got %s", after.ArinStatus)
	}
	if after.ArinAttempts != 0 {
		t.Errorf("arin_attempts should reset to 0 for the new direction, got %d", after.ArinAttempts)
	}
}

func TestReturnConfirm_OK_NeverRegisteredStaysNone(t *testing.T) {
	// arin_status='none' (pool without an upstream handle) shouldn't
	// promote to 'removing' — there's nothing to deassign upstream.
	f, allocID, _ := setupReturnScenario(t, "return_requested", "none")
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/allocations/"+allocID.String()+"/return-confirm", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	after := f.allocations[allocID]
	if after.Status != "returned" {
		t.Errorf("status: %s", after.Status)
	}
	if after.ArinStatus != "none" {
		t.Errorf("arin_status should stay 'none', got %s", after.ArinStatus)
	}
}

func TestReturnConfirm_EmptyBodyAllowed(t *testing.T) {
	f, allocID, _ := setupReturnScenario(t, "return_requested", "none")
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/allocations/"+allocID.String()+"/return-confirm", nil)
	if rec.Code != http.StatusOK {
		t.Errorf("got %d", rec.Code)
	}
}

func TestReturnConfirm_WrongStateIs409(t *testing.T) {
	f, allocID, _ := setupReturnScenario(t, "active", "none")
	rec := do(t, mountWith(f, globalPrincipal()),
		"POST", "/lir/allocations/"+allocID.String()+"/return-confirm", nil)
	if rec.Code != http.StatusConflict {
		t.Errorf("got %d", rec.Code)
	}
}

// The table in the database's error says whether the block itself is in use.
func TestReturnConfirm_Refused(t *testing.T) {
	fk := func(table string) error { return &pgconn.PgError{Code: "23503", TableName: table} }
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	const general = "a related record is missing, or other records still refer to this one"
	for name, tc := range map[string]struct {
		err    error
		code   int
		detail string
	}{
		"subnet":           {fk("subnets"), 409, msgBlockInUse},
		"child supernet":   {fk("supernets"), 409, msgBlockInUse},
		"other table":      {fk("lir_allocations"), 409, general},
		"not a reference":  {&pgconn.PgError{Code: "23505", TableName: "subnets"}, 409, "a record with these values already exists"},
		"owner is another": {&pgconn.PgError{Code: "P0001"}, 500, "internal error"},
		"no database":      {errors.New("connection lost"), 500, "internal error"},
	} {
		f, allocID, _ := setupReturnScenario(t, "return_requested", "registered")
		f.confirmErr = tc.err
		logs.Reset()
		rec := do(t, mount(f), "POST", "/lir/allocations/"+allocID.String()+"/return-confirm", nil)
		if rec.Code != tc.code || strings.TrimSpace(rec.Body.String()) != `{"detail":"`+tc.detail+`"}` {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		var pgErr *pgconn.PgError
		if got := logs.String(); strings.Count(got, "request_failed") != 1 ||
			errors.As(tc.err, &pgErr) && !strings.Contains(got, `"sqlstate":"`+pgErr.Code+`","table":"`+pgErr.TableName+`"`) {
			t.Errorf("%s: logged %s", name, got)
		}
		if len(f.audit) != 0 {
			t.Errorf("%s: %d audit rows for a refused return", name, len(f.audit))
		}
	}
}

func TestReturnConfirm_AuditNamesTheBlock(t *testing.T) {
	for want, tc := range map[string]struct {
		there, keep bool
		readErr     error // of the read after the return
	}{
		"deleted from IPAM":          {true, false, nil},
		"still in IPAM":              {true, true, nil},
		"was already gone from IPAM": {false, false, nil},
		"not known":                  {true, false, errors.New("connection lost")},
	} {
		f, allocID, orgID := setupReturnScenario(t, "return_requested", "registered")
		a := f.allocations[allocID]
		a.TenantSupernetID, a.Prefix = uuid.New(), "10.20.0.0/28"
		f.allocations[allocID], f.keepSupernet, f.errAfterReturn = a, tc.keep, tc.readErr
		if tc.there {
			f.supernets[a.TenantSupernetID] = dbq.GetSupernetForLirAttachRow{ID: a.TenantSupernetID}
		}
		if rec := do(t, mount(f), "POST", "/lir/allocations/"+allocID.String()+"/return-confirm", map[string]any{"notes": "n"}); rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		if len(f.audit) != 1 {
			t.Fatalf("%d audit rows, want 1", len(f.audit))
		}
		var got map[string]string
		if err := json.Unmarshal(f.audit[0].MetadataJson, &got); err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string]string{
			"tenant_supernet_id": a.TenantSupernetID.String(), "prefix": a.Prefix, "organization_id": orgID.String(),
			"prior_arin_status": "registered", "new_arin_status": "removing", "notes": "n", "tenant_supernet": want,
		} {
			if got[k] != v {
				t.Errorf("%s = %q, want %q", k, got[k], v)
			}
		}
	}
}
