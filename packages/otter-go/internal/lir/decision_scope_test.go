package lir

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

func (f *fakeQ) ListSiteIDsForExpansion(_ context.Context, a dbq.ListSiteIDsForExpansionParams) ([]uuid.UUID, error) {
	f.lastSites = &a
	return f.sites, nil
}

// Only NIC staff decide. A tenant's limit covers its own organization, so it
// must not be enough to approve one's own request.
func TestDecisions_NeedUnlimited(t *testing.T) {
	for _, d := range []struct {
		name, code, path string
		body             map[string]any
		setup            func(*testing.T) (*fakeQ, uuid.UUID, uuid.UUID)
	}{
		{"approve", capRequestsApprove, "/lir/requests/ID/approve", nil, setupApproveScenario},
		{"reject", capRequestsReject, "/lir/requests/ID/reject", map[string]any{"reason": "x"}, setupApproveScenario},
		{"confirm return", capAllocationsReturnConfirm, "/lir/allocations/ID/return-confirm", nil,
			func(t *testing.T) (*fakeQ, uuid.UUID, uuid.UUID) {
				return setupReturnScenario(t, "return_requested", "none")
			}},
		{"retry ARIN", capAllocationsArinRetry, "/lir/allocations/ID/arin/retry", nil,
			func(t *testing.T) (*fakeQ, uuid.UUID, uuid.UUID) { return setupReturnScenario(t, "active", "failed") }},
	} {
		org := func(f *fakeQ, id uuid.UUID) uuid.UUID {
			if r, ok := f.requests[id]; ok {
				return r.OrganizationID
			}
			return f.allocations[id].OrganizationID
		}
		limitedTo := func(id uuid.UUID) auth.Scope { return auth.Scope{OrganizationIDs: map[uuid.UUID]struct{}{id: {}}} }
		for name, tc := range map[string]struct {
			principal func(own uuid.UUID) auth.Principal
			want      int
		}{
			"own organization":     {func(own uuid.UUID) auth.Principal { return orgScopedPrincipal(own) }, 403},
			"another organization": {func(uuid.UUID) auth.Principal { return orgScopedPrincipal(uuid.New()) }, 403},
			"scope without target": {func(uuid.UUID) auth.Principal { return orgScopedPrincipal() }, 403},
			"limited mapped role": {func(own uuid.UUID) auth.Principal {
				return auth.Principal{Capabilities: []string{d.code}, IdpScopes: map[string]auth.Scope{d.code: limitedTo(own)}}
			}, 403},
			"unlimited": {func(uuid.UUID) auth.Principal { return globalPrincipal() }, 200},
			"unlimited with a narrower role": {func(uuid.UUID) auth.Principal {
				return auth.Principal{Capabilities: []string{"*", d.code},
					Scopes: map[string]auth.Scope{"*": auth.GlobalScope(), d.code: limitedTo(uuid.New())}}
			}, 200},
		} {
			t.Run(d.name+"/"+name, func(t *testing.T) {
				f, id, _ := d.setup(t)
				before, beforeAlloc := f.requests[id], f.allocations[id]
				path := func(id uuid.UUID) string { return strings.Replace(d.path, "ID", id.String(), 1) }
				h := mountWith(f, tc.principal(org(f, id)))
				rec := do(t, h, "POST", path(id), d.body)
				if rec.Code != tc.want {
					t.Fatalf("%d %s, want %d", rec.Code, rec.Body, tc.want)
				}
				if tc.want != http.StatusForbidden {
					return
				}
				if f.requests[id] != before || f.allocations[id] != beforeAlloc || f.approveCalled != nil {
					t.Error("refused, but something changed")
				}
				if missing := do(t, h, "POST", path(uuid.New()), d.body); missing.Code != rec.Code || missing.Body.String() != rec.Body.String() {
					t.Errorf("missing: %d %s, existing: %d %s; want the same", missing.Code, missing.Body, rec.Code, rec.Body)
				}
			})
		}
	}
}

// A limited caller can name only sites its scope covers. The answer must not
// tell whether another site exists.
func TestSubmit_SiteScope(t *testing.T) {
	org, site := uuid.New(), uuid.New()
	send := func(p auth.Principal, f *fakeQ, siteID any) (int, string) {
		rec := do(t, mountWith(f, p), "POST", "/lir/requests/", map[string]any{
			"organization_id": org, "site_id": siteID, "ip_family": 4, "prefix_length": 28, "justification": "x"})
		return rec.Code, rec.Body.String()
	}
	fake := func() *fakeQ { f := newFake(); f.sites = []uuid.UUID{site}; return f }

	f := fake()
	if code, body := send(orgScopedPrincipal(org), f, site); code != 201 || f.createdRequest.SiteID == nil || *f.createdRequest.SiteID != site {
		t.Errorf("site in scope: %d %s", code, body)
	}
	if f.lastSites == nil || len(f.lastSites.OrganizationIds) != 1 || f.lastSites.OrganizationIds[0] != org {
		t.Errorf("sites looked up with %+v", f.lastSites)
	}
	f = fake()
	if code, body := send(orgScopedPrincipal(org), f, uuid.New()); code != 403 || f.createdRequest != nil {
		t.Errorf("site outside the scope: %d %s", code, body)
	}
	for name, p := range map[string]auth.Principal{"limited": orgScopedPrincipal(org), "unlimited": globalPrincipal()} {
		f = fake()
		if code, body := send(p, f, nil); code != 201 || f.lastSites != nil {
			t.Errorf("%s, no site: %d %s, sites looked up %v", name, code, body, f.lastSites != nil)
		}
	}
	f = fake()
	if code, body := send(globalPrincipal(), f, uuid.New()); code != 201 {
		t.Errorf("unlimited, any site: %d %s", code, body)
	}
}
