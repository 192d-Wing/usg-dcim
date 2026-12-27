package dashboards

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/auth/authtest"
)

func scopedTo(s auth.Scope) auth.Principal {
	return authtest.PrincipalWithScopes(
		[]string{capDashboardsRead}, map[string]auth.Scope{capDashboardsRead: s})
}

func siteScope(ids ...uuid.UUID) auth.Scope {
	m := map[uuid.UUID]struct{}{}
	for _, id := range ids {
		m[id] = struct{}{}
	}
	return auth.Scope{SiteIDs: m}
}

// Every single-object dashboard answers for a site in the caller's
// scope and refuses one outside it.
func TestSingleDashboards_SiteScope(t *testing.T) {
	site, region := uuid.New(), uuid.New()
	id := uuid.NewString()
	base := fakeQ{siteRegion: region}
	rack := dbq.Rack{SiteID: site}
	routes := map[string]http.Handler{
		"/dashboards/assets/" + id:                    mountAd(&fakeAdQ{fakeQ: base, asset: dbq.Asset{SiteID: site}}),
		"/dashboards/buildings/" + id:                 mountBd(&fakeBdQ{fakeQ: base, building: dbq.Building{SiteID: site}}),
		"/dashboards/racks/" + id:                     mountRd(&fakeRdQ{fakeQ: base, rack: rack}),
		"/dashboards/sites/" + site.String():          mountSd(&fakeSdQ{fakeQ: base}, 600),
		"/dashboards/forecast/racks/" + id:            mountFc(&fakeFcQ{fakeQ: base, rack: rack}),
		"/dashboards/forecast/sites/" + site.String(): mountFc(&fakeFcQ{fakeQ: base}),
	}
	callers := []struct {
		name  string
		scope auth.Scope
		want  int
	}{
		{"own site", siteScope(site), http.StatusOK},
		{"own region", auth.Scope{RegionIDs: map[uuid.UUID]struct{}{region: {}}}, http.StatusOK},
		{"no limit", auth.GlobalScope(), http.StatusOK},
		{"other site", siteScope(uuid.New()), http.StatusForbidden},
		{"enclave only", auth.Scope{Enclaves: map[string]struct{}{"X": {}}}, http.StatusForbidden},
	}
	for path, h := range routes {
		for _, c := range callers {
			rec := authtest.ServeRequest(h, scopedTo(c.scope), "GET", path, nil)
			if rec.Code != c.want {
				t.Errorf("%s as %s: status = %d, want %d: %s", path, c.name, rec.Code, c.want, rec.Body)
			}
		}
	}
}

func checkFilter(t *testing.T, what string, got, want []uuid.UUID) {
	t.Helper()
	if !slices.Equal(got, want) || (got == nil) != (want == nil) {
		t.Errorf("%s filter = %#v, want %#v", what, got, want)
	}
}

func mustGet(t *testing.T, h http.Handler, p auth.Principal, path string) {
	t.Helper()
	if rec := authtest.ServeRequest(h, p, "GET", path, nil); rec.Code != http.StatusOK {
		t.Fatalf("%s: status = %d: %s", path, rec.Code, rec.Body)
	}
}

// Every multi-site dashboard passes the caller's sites to each query:
// nil for no limit, and an empty non-nil slice when no site is reachable.
func TestMultiSiteDashboards_ScopeFilter(t *testing.T) {
	site := uuid.New()
	cases := []struct {
		name  string
		scope auth.Scope
		want  []uuid.UUID
	}{
		{"one site", siteScope(site), []uuid.UUID{site}},
		{"no limit", auth.GlobalScope(), nil},
		{"enclave only", auth.Scope{Enclaves: map[string]struct{}{"X": {}}}, []uuid.UUID{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			check := func(what string, got []uuid.UUID) { checkFilter(t, what, got, c.want) }
			get := func(h http.Handler, path string) { mustGet(t, h, scopedTo(c.scope), path) }

			ent := &fakeQ{}
			get(mount(ent, 600), "/dashboards/enterprise")
			if len(ent.siteParams) != 2 || len(ent.rackParams) != 1 || len(ent.gotScopes) != 4 {
				t.Fatalf("unexpected query counts: %d %d %d", len(ent.siteParams), len(ent.rackParams), len(ent.gotScopes))
			}
			check("total sites", ent.siteParams[0].SiteIDs)
			check("active sites", ent.siteParams[1].SiteIDs)
			check("racks", ent.rackParams[0].ScopeSiteIds)
			for _, s := range ent.gotScopes {
				check("aggregate", s)
			}

			ar := &fakeArQ{}
			get(mountAr(ar), "/dashboards/sites/at-risk")
			check("at-risk", ar.gotScope)

			fs := &fakeFsQ{}
			get(mountFs(fs), "/dashboards/free-space")
			check("free-space", fs.gotFilter.ScopeSiteIds)

			fc := &fakeFcQ{}
			get(mountFc(fc), "/dashboards/forecast/racks")
			check("forecast", fc.rackListParams.ScopeSiteIds)
		})
	}
}

// A failed scope lookup must refuse the request, not drop the filter.
func TestMultiSiteDashboards_ScopeLookupFailure(t *testing.T) {
	f := &fakeQ{expandErr: errFake}
	rec := authtest.ServeRequest(mount(f, 600), scopedTo(siteScope(uuid.New())), "GET", "/dashboards/enterprise", nil)
	if rec.Code != http.StatusInternalServerError || len(f.siteParams) != 0 {
		t.Errorf("status = %d after %d queries, want 500 and none", rec.Code, len(f.siteParams))
	}
}
