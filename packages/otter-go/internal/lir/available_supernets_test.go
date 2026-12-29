package lir

import (
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

const availablePath = "/lir/pools/POOL/available-supernets"

// picker may change pools, and read supernets within scope.
func picker(scope auth.Scope) auth.Principal {
	return auth.Principal{Capabilities: []string{capPoolsUpdate, capSupernetsRead}, Scopes: map[string]auth.Scope{
		capPoolsUpdate: auth.GlobalScope(), capSupernetsRead: scope}}
}

func TestAvailableSupernets_Denied(t *testing.T) {
	limited := picker(auth.GlobalScope())
	limited.Scopes[capPoolsUpdate] = auth.Scope{OrganizationIDs: map[uuid.UUID]struct{}{uuid.New(): {}}}
	for name, p := range map[string]auth.Principal{
		"no ipam:supernets:read":   {Capabilities: []string{"lir:*:*"}},
		"no lir:pools:update":      {Capabilities: []string{"lir:pools:read", "ipam:*:*"}},
		"limited lir:pools:update": limited,
	} {
		x := newPoolFixture()
		if rec := x.send(p, "GET", availablePath, ""); rec.Code != http.StatusForbidden || x.f.lastAvailable != nil {
			t.Errorf("%s: %d %s, queried = %v; want 403 and no query", name, rec.Code, rec.Body, x.f.lastAvailable != nil)
		}
	}
}

// The scope that reaches the query is that of ipam:supernets:read, and the
// count gets the same one as the list.
func TestAvailableSupernets_FabricScope(t *testing.T) {
	fabric, id := uuid.New(), map[uuid.UUID]struct{}{uuid.New(): {}}
	for name, tc := range map[string]struct {
		scope   auth.Scope
		queried bool
		want    []uuid.UUID
	}{
		"unlimited":     {auth.GlobalScope(), true, nil},
		"one fabric":    {auth.Scope{FabricIDs: map[uuid.UUID]struct{}{fabric: {}}}, true, []uuid.UUID{fabric}},
		"only a region": {auth.Scope{RegionIDs: id}, false, nil},
		"only an org":   {auth.Scope{OrganizationIDs: id}, false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			x := newPoolFixture()
			rec := x.send(picker(tc.scope), "GET", availablePath+"?page=3&page_size=20", "")
			if want := `{"items":[],"total":0,"limit":20,"offset":40}`; rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
				t.Errorf("%d %s, want %s", rec.Code, rec.Body, want)
			}
			if queried := x.f.lastAvailable != nil; queried != tc.queried {
				t.Fatalf("queried = %v, want %v", queried, tc.queried)
			}
			if !tc.queried {
				return
			}
			if got := x.f.lastAvailable.ScopeFabricIds; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("list scope = %v, want %v", got, tc.want)
			}
			if got := x.f.lastAvailCount.ScopeFabricIds; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("count scope = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAvailableSupernets_Search(t *testing.T) {
	p := picker(auth.GlobalScope())
	for name, tc := range map[string]struct {
		q, want string
		code    int
	}{
		"none":                       {"", "", 200},
		"trimmed":                    {"  10.0 ", "10.0", 200},
		"wildcards":                  {`%_\`, `%_\`, 200},
		"100 characters":             {strings.Repeat("é", 100), strings.Repeat("é", 100), 200},
		"100 characters and a space": {strings.Repeat("a", 100) + " ", strings.Repeat("a", 100), 200},
		"101 characters":             {strings.Repeat("a", 101), "", 400},
	} {
		x := newPoolFixture()
		rec := x.send(p, "GET", availablePath+"?q="+url.QueryEscape(tc.q), "")
		if rec.Code != tc.code {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body, tc.code)
			continue
		}
		if tc.code != 200 {
			if x.f.lastAvailable != nil {
				t.Errorf("%s: queried", name)
			}
			continue
		}
		if l, c := x.f.lastAvailable, x.f.lastAvailCount; l.Search != tc.want || c.Search != tc.want {
			t.Errorf("%s: searched %q, counted %q, want %q", name, l.Search, c.Search, tc.want)
		}
	}
}

func TestAvailableSupernets_PoolLimits(t *testing.T) {
	for _, family := range []int16{4, 6} {
		f := newFake()
		pool, _ := setupPoolAndSupernet(f, family)
		poolFixture{f: f, pool: pool}.send(picker(auth.GlobalScope()), "GET", availablePath, "")
		l, c := f.lastAvailable, f.lastAvailCount
		if l == nil || c == nil {
			t.Fatalf("family %d: not queried", family)
		}
		if l.IPFamily != family || l.MaxPrefixLength != 29 || l.LandingFabricSlug != LandingFabricSlug {
			t.Errorf("family %d: list %+v", family, l)
		}
		if c.IPFamily != family || c.MaxPrefixLength != 29 || c.LandingFabricSlug != LandingFabricSlug {
			t.Errorf("family %d: count %+v", family, c)
		}
	}
}

// A caller who can read no fabric gets the same 404 as anyone else.
func TestAvailableSupernets_UnknownPool(t *testing.T) {
	for _, scope := range []auth.Scope{auth.GlobalScope(), {RegionIDs: map[uuid.UUID]struct{}{uuid.New(): {}}}} {
		x := newPoolFixture()
		clear(x.f.pools)
		if rec := x.send(picker(scope), "GET", availablePath, ""); rec.Code != 404 || !strings.Contains(rec.Body.String(), msgPoolNotFound) {
			t.Errorf("%d %s, want 404", rec.Code, rec.Body)
		}
	}
}
