package search

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/auth/authtest"
)

func scopedTo(capCode string, s auth.Scope) auth.Principal {
	return authtest.PrincipalWithScopes([]string{capCode}, map[string]auth.Scope{capCode: s})
}

func siteScope(ids ...uuid.UUID) auth.Scope {
	m := map[uuid.UUID]struct{}{}
	for _, id := range ids {
		m[id] = struct{}{}
	}
	return auth.Scope{SiteIDs: m}
}

// Every search query carries the caller's filter: nil for no limit, and
// an empty non-nil slice when nothing is reachable.
func TestGlobalSearch_ScopeFilters(t *testing.T) {
	site, fabric := uuid.New(), uuid.New()
	none := []uuid.UUID{}
	for _, c := range []struct {
		name           string
		scope          auth.Scope
		sites, fabrics []uuid.UUID
	}{
		{"site", siteScope(site), []uuid.UUID{site}, none},
		{"fabric", auth.Scope{FabricIDs: map[uuid.UUID]struct{}{fabric: {}}}, none, []uuid.UUID{fabric}},
		{"no limit", auth.GlobalScope(), nil, nil},
	} {
		f := &fakeQ{ips: []dbq.SearchIPAddressesByHostRow{{ID: uuid.New()}}}
		rec := authtest.ServeRequest(mount(f), scopedTo(capSearchRead, c.scope), "GET", "/search?q=10.0.0.5", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d: %s", c.name, rec.Code, rec.Body)
		}
		if len(f.gotSiteFilters) != 5 {
			t.Fatalf("%s: %d site-filtered queries, want 5", c.name, len(f.gotSiteFilters))
		}
		for i, got := range f.gotSiteFilters {
			checkFilter(t, c.name, i, got, c.sites)
		}
		checkFilter(t, c.name+" fabrics", 0, f.gotFabricFilter, c.fabrics)
	}
}

func checkFilter(t *testing.T, name string, i int, got, want []uuid.UUID) {
	t.Helper()
	if !slices.Equal(got, want) || (got == nil) != (want == nil) {
		t.Errorf("%s: filter %d = %#v, want %#v", name, i, got, want)
	}
}
