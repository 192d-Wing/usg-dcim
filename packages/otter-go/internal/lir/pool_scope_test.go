package lir

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

// poolFixture has one pool, one block attached to it and one that is free.
type poolFixture struct {
	f                    *fakeQ
	pool, attached, free uuid.UUID
}

func newPoolFixture() poolFixture {
	f := newFake()
	pool, free := setupPoolAndSupernet(f, 4)
	attached := uuid.New()
	f.supernets[attached] = dbq.GetSupernetForLirAttachRow{ID: attached, Prefix: "10.1.0.0/16", LirPoolID: &pool}
	return poolFixture{f: f, pool: pool, attached: attached, free: free}
}

func (x poolFixture) changed() bool {
	f := x.f
	return f.created != nil || f.updated != nil || f.deleted != nil || f.attached != nil || f.detached != nil || len(f.audit) != 0
}

// send makes the request as p. POOL, ATTACHED and FREE stand for the IDs.
func (x poolFixture) send(p auth.Principal, method, path, body string) *httptest.ResponseRecorder {
	fill := strings.NewReplacer("POOL", x.pool.String(), "ATTACHED", x.attached.String(), "FREE", x.free.String())
	rec := httptest.NewRecorder()
	mountWith(x.f, p).ServeHTTP(rec, httptest.NewRequest(method, fill.Replace(path), strings.NewReader(fill.Replace(body))))
	return rec
}

var poolChanges = []struct {
	name, capability, method, path, body string
	ok                                   int
}{
	{"create", "lir:pools:create", "POST", "/lir/pools",
		`{"name":"p","slug":"p","ip_family":4,"min_prefix_length":20,"max_prefix_length":29}`, 201},
	{"update", "lir:pools:update", "PATCH", "/lir/pools/POOL", `{"name":"new"}`, 200},
	{"delete", "lir:pools:delete", "DELETE", "/lir/pools/POOL", "", 204},
	{"attach", "lir:pools:update", "POST", "/lir/pools/POOL/supernets", `{"supernet_id":"FREE"}`, 204},
	{"detach", "lir:pools:update", "DELETE", "/lir/pools/POOL/supernets/ATTACHED", "", 204},
}

// Pools belong to no organization, so any scope limit refuses a change.
func TestPoolChanges_LimitedVersusUnlimited(t *testing.T) {
	id := map[uuid.UUID]struct{}{uuid.New(): {}}
	label := map[string]struct{}{"x": {}}
	org := auth.Scope{OrganizationIDs: id}
	type caller struct {
		p       auth.Principal
		allowed bool
	}
	callers := map[string]caller{
		"unlimited":     {auth.Principal{Capabilities: []string{"*"}, Scopes: map[string]auth.Scope{"*": auth.GlobalScope()}}, true},
		"no scope info": {auth.Principal{Capabilities: []string{"lir:*:*"}}, true},
		"unlimited with a narrower limited role": {auth.Principal{
			Capabilities: []string{"lir:*:*", "lir:pools:create", "lir:pools:update", "lir:pools:delete"},
			Scopes: map[string]auth.Scope{"lir:*:*": auth.GlobalScope(),
				"lir:pools:create": org, "lir:pools:update": org, "lir:pools:delete": org}}, true},
		"unlimited mapped role, limited direct role": {auth.Principal{Capabilities: []string{"*"},
			Scopes: map[string]auth.Scope{"*": org}, IdpScopes: map[string]auth.Scope{"*": auth.GlobalScope()}}, true},
		"unlimited for something else": {auth.Principal{Capabilities: []string{"lir:*:*", "dns:zones:read"},
			Scopes: map[string]auth.Scope{"lir:*:*": org, "dns:zones:read": auth.GlobalScope()}}, false},
		"unresolved mapping": {auth.Principal{Capabilities: []string{"*"}, IdpScopes: map[string]auth.Scope{"*": {}}}, false},
	}
	for dim, s := range map[string]auth.Scope{
		"organization": org, "site": {SiteIDs: id}, "region": {RegionIDs: id}, "site group": {SiteGroupIDs: id},
		"fabric": {FabricIDs: id}, "enclave": {Enclaves: label}, "classification": {Classifications: label},
		"organization name": {Organizations: label},
	} {
		callers[dim+", direct role"] = caller{auth.Principal{Capabilities: []string{"*"}, Scopes: map[string]auth.Scope{"*": s}}, false}
		callers[dim+", mapped role"] = caller{auth.Principal{Capabilities: []string{"lir:*:*"}, IdpScopes: map[string]auth.Scope{"lir:*:*": s}}, false}
	}
	for name, c := range callers {
		for _, rq := range poolChanges {
			t.Run(name+"/"+rq.name, func(t *testing.T) {
				x := newPoolFixture()
				rec := x.send(c.p, rq.method, rq.path, rq.body)
				want := http.StatusForbidden
				if c.allowed {
					want = rq.ok
				}
				if rec.Code != want {
					t.Errorf("status = %d, want %d (body=%s)", rec.Code, want, rec.Body)
				}
				if x.changed() != c.allowed {
					t.Errorf("changed or audited = %v, want %v", x.changed(), c.allowed)
				}
			})
		}
	}
}

// Each capability is judged by its own limit.
func TestPoolChanges_LimitIsPerCapability(t *testing.T) {
	p := auth.Principal{Capabilities: []string{"lir:pools:update", "lir:pools:delete"}, Scopes: map[string]auth.Scope{
		"lir:pools:update": auth.GlobalScope(),
		"lir:pools:delete": {OrganizationIDs: map[uuid.UUID]struct{}{uuid.New(): {}}},
	}}
	for _, rq := range poolChanges {
		want := http.StatusForbidden
		if rq.capability == "lir:pools:update" {
			want = rq.ok
		}
		if rec := newPoolFixture().send(p, rq.method, rq.path, rq.body); rec.Code != want {
			t.Errorf("%s = %d %s, want %d", rq.name, rec.Code, rec.Body, want)
		}
	}
}

func limitedPoolAdmin() auth.Principal {
	return auth.Principal{Capabilities: []string{"lir:pools:*"}, Scopes: map[string]auth.Scope{
		"lir:pools:*": {OrganizationIDs: map[uuid.UUID]struct{}{uuid.New(): {}}}}}
}

func TestPoolReads_LimitedAdministratorAllowed(t *testing.T) {
	for _, path := range []string{"/lir/pools", "/lir/pools/POOL", "/lir/pools/POOL/supernets"} {
		if rec := newPoolFixture().send(limitedPoolAdmin(), "GET", path, ""); rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d %s, want 200", path, rec.Code, rec.Body)
		}
	}
}

// The refusal comes before the pool is read, so it does not depend on it.
func TestPoolChanges_RefusalSameForMissingPool(t *testing.T) {
	for _, rq := range poolChanges {
		found := newPoolFixture().send(limitedPoolAdmin(), rq.method, rq.path, rq.body)
		x := newPoolFixture()
		clear(x.f.pools)
		clear(x.f.supernets)
		missing := x.send(limitedPoolAdmin(), rq.method, rq.path, rq.body)
		if found.Code != http.StatusForbidden || missing.Code != found.Code || missing.Body.String() != found.Body.String() {
			t.Errorf("%s: %d %q, for a missing pool %d %q; want the same 403", rq.name, found.Code, found.Body, missing.Code, missing.Body)
		}
	}
}
