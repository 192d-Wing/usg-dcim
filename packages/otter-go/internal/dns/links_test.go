package dns

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

var (
	fabric1, fabric2 = uuid.New(), uuid.New()
	site1, site2     = uuid.New(), uuid.New()
	near, far        = uuid.New(), uuid.New() // in fabric1/site1, fabric2/site2
)

// twoFabricQ places far in fabric2 and site2, and everything else in
// fabric1 and site1. A key's parent has the key's own id.
type twoFabricQ struct {
	fakeQ
	catalogKeys bool
	dashboard   dbq.ListDnsServersForDashboardParams
}

func fabricOf(id uuid.UUID) uuid.UUID {
	if id == far {
		return fabric2
	}
	return fabric1
}
func siteOf(id uuid.UUID) uuid.UUID {
	if id == far {
		return site2
	}
	return site1
}

func (*twoFabricQ) GetDnsZone(_ context.Context, id uuid.UUID) (dbq.DnsZone, error) {
	return dbq.DnsZone{ID: id, FabricID: fabricOf(id)}, nil
}
func (*twoFabricQ) GetDnsServer(_ context.Context, id uuid.UUID) (dbq.GetDnsServerRow, error) {
	return dbq.GetDnsServerRow{ID: id, FabricID: fabricOf(id), SiteID: siteOf(id), Role: "auth"}, nil
}
func (*twoFabricQ) SetDnsServerRenderStatus(context.Context, dbq.SetDnsServerRenderStatusParams) (int64, error) {
	return 1, nil
}
func (*twoFabricQ) SetDnsHealthCheckResult(context.Context, dbq.SetDnsHealthCheckResultParams) (int64, error) {
	return 1, nil
}
func (q *twoFabricQ) GetDnsKey(_ context.Context, id uuid.UUID) (dbq.DnsKey, error) {
	now := time.Now()
	if q.catalogKeys {
		return dbq.DnsKey{ID: id, CatalogID: &id, RetiredAt: &now}, nil
	}
	return dbq.DnsKey{ID: id, ZoneID: &id, RetiredAt: &now}, nil
}
func (*twoFabricQ) GetDnsCatalogZoneFabricID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return fabricOf(id), nil
}
func (*twoFabricQ) GetDnsHealthCheckFabricID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return fabricOf(id), nil
}
func (*twoFabricQ) GetDnsViewFabricID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return fabricOf(id), nil
}
func (*twoFabricQ) GetDnsRecordFabricID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return fabricOf(id), nil
}
func (*twoFabricQ) GetDnsServerFabricID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return fabricOf(id), nil
}
func (*twoFabricQ) GetAnycastGroupFabricID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return fabricOf(id), nil
}
func (*twoFabricQ) GetBgpPeerSiteID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return siteOf(id), nil
}
func (q *twoFabricQ) ListDnsServersForDashboard(_ context.Context, a dbq.ListDnsServersForDashboardParams) ([]dbq.ListDnsServersForDashboardRow, error) {
	q.dashboard = a
	return nil, nil
}

func limited(s auth.Scope) auth.Principal {
	return auth.Principal{Capabilities: []string{"*"}, Scopes: map[string]auth.Scope{"*": s}}
}

var (
	fabricUser = limited(auth.Scope{FabricIDs: map[uuid.UUID]struct{}{fabric1: {}}})
	siteUser   = limited(auth.Scope{SiteIDs: map[uuid.UUID]struct{}{site1: {}}})
	bothUser   = limited(auth.Scope{
		FabricIDs: map[uuid.UUID]struct{}{fabric1: {}}, SiteIDs: map[uuid.UUID]struct{}{site1: {}}})
)

func call(q *twoFabricQ, p auth.Principal, method, path, body string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	(&Handler{Q: q}).Mount(r)
	req := httptest.NewRequest(method, "/dns"+path, strings.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// Every /dns route must check a permission: without one the scope
// lookups treat the caller as unrestricted.
func TestEveryRouteRequiresACapability(t *testing.T) {
	r := chi.NewRouter()
	(&Handler{Q: &twoFabricQ{}}).Mount(r)
	n := 0
	err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		n++
		path := strings.NewReplacer("/dns/", "/", "{id}", near.String(), "{entry_id}", near.String(), "{role}", "ksk").Replace(route)
		if rec := call(&twoFabricQ{}, auth.Principal{}, method, path, "{}"); rec.Code != http.StatusForbidden ||
			!strings.Contains(rec.Body.String(), "missing_capability") {
			t.Errorf("%s %s: got %d %s", method, route, rec.Code, rec.Body.String())
		}
		return nil
	})
	if err != nil || n < 50 {
		t.Fatalf("walked %d routes, err=%v", n, err)
	}
}

// Requests on a single item: allowed in fabric1, refused in fabric2.
func TestItemsHonorScope(t *testing.T) {
	metrics := `{"interval_seconds":30,"queries":1}`
	cases := []struct {
		name, method, path, body string
		collector                bool // also open to a caller scoped to the server's site
	}{
		{"zone", "GET", "/zones/ID", "", false},
		{"server", "GET", "/servers/ID", "", false},
		{"server metrics", "GET", "/servers/ID/metrics", "", false},
		{"health result", "POST", "/health-checks/ID/result", `{"status":"healthy"}`, false},
		{"delete key", "DELETE", "/keys/ID", "", false},
		{"bundle", "GET", "/servers/ID/bundle", "", true},
		{"render status", "POST", "/servers/ID/render-status", `{"status":"ok"}`, true},
		{"post metrics", "POST", "/servers/ID/metrics", metrics, true},
	}
	for _, c := range cases {
		for _, catalogKeys := range []bool{false, true} {
			q := &twoFabricQ{catalogKeys: catalogKeys}
			send := func(p auth.Principal, id uuid.UUID) *httptest.ResponseRecorder {
				return call(q, p, c.method, strings.ReplaceAll(c.path, "ID", id.String()), c.body)
			}
			if rec := send(fabricUser, near); rec.Code >= 300 {
				t.Errorf("%s in fabric: got %d (%s)", c.name, rec.Code, rec.Body.String())
			}
			if rec := send(fabricUser, far); rec.Code != http.StatusForbidden {
				t.Errorf("%s other fabric: got %d", c.name, rec.Code)
			}
			if rec := send(siteUser, near); (rec.Code < 300) != c.collector {
				t.Errorf("%s site-scoped: got %d, allowed should be %v", c.name, rec.Code, c.collector)
			}
			if rec := send(siteUser, far); rec.Code != http.StatusForbidden {
				t.Errorf("%s other site: got %d", c.name, rec.Code)
			}
		}
	}
}

func TestLinksHonorScope(t *testing.T) {
	const bad, denied = http.StatusBadRequest, http.StatusForbidden
	ids := strings.NewReplacer("{f1}", fabric1.String(), "{near}", near.String(), "{far}", far.String(),
		"{s1}", site1.String(), "{s2}", site2.String())
	cases := []struct {
		name, method, path, body, ok, outside string
		want                                  int
	}{
		{"record view", "POST", "/records", `{"zone_id":"{near}","name":"a","type":"A","data":{"target":"10.0.0.1"},"view_id":"TARGET"}`, "{near}", "{far}", bad},
		{"record check", "POST", "/records", `{"zone_id":"{near}","name":"a","type":"A","data":{"target":"10.0.0.1"},"health_check_id":"TARGET"}`, "{near}", "{far}", bad},
		{"record update view", "PATCH", "/records/{near}", `{"view_id":"TARGET"}`, "{near}", "{far}", bad},
		{"record update check", "PATCH", "/records/{near}", `{"health_check_id":"TARGET"}`, "{near}", "{far}", bad},
		{"zone site", "POST", "/zones", `{"name":"z","kind":"site","fabric_id":"{f1}","site_id":"TARGET"}`, "{s1}", "{s2}", denied},
		{"server site", "POST", "/servers", `{"name":"n","site_id":"TARGET","fabric_id":"{f1}","role":"auth","unicast_ip":"10.0.0.1"}`, "{s1}", "{s2}", denied},
		{"server group", "POST", "/servers", `{"name":"n","site_id":"{s1}","fabric_id":"{f1}","role":"auth","unicast_ip":"10.0.0.1","anycast_group_id":"TARGET"}`, "{near}", "{far}", bad},
		{"server update group", "PATCH", "/servers/{near}", `{"anycast_group_id":"TARGET"}`, "{near}", "{far}", bad},
		{"binding peer", "POST", "/anycast-bindings", `{"dns_server_id":"{near}","bgp_peer_id":"TARGET"}`, "{near}", "{far}", denied},
	}
	for _, c := range cases {
		send := func(target string) *httptest.ResponseRecorder {
			fill := func(s string) string { return ids.Replace(strings.ReplaceAll(s, "TARGET", target)) }
			return call(&twoFabricQ{}, bothUser, c.method, fill(c.path), fill(c.body))
		}
		if rec := send(c.ok); rec.Code >= 300 {
			t.Errorf("%s in scope: got %d (%s)", c.name, rec.Code, rec.Body.String())
		}
		if rec := send(c.outside); rec.Code != c.want {
			t.Errorf("%s outside: got %d, want %d (%s)", c.name, rec.Code, c.want, rec.Body.String())
		}
	}
}

func TestDashboardPassesFabricScope(t *testing.T) {
	for _, c := range []struct {
		p    auth.Principal
		want int
	}{{fabricUser, 1}, {siteUser, 0}} { // empty, not nil: nil means every fabric
		q := &twoFabricQ{}
		if rec := call(q, c.p, "GET", "/dashboard", ""); rec.Code != http.StatusOK {
			t.Fatalf("got %d", rec.Code)
		}
		if got := q.dashboard.ScopeFabricIds; got == nil || len(got) != c.want {
			t.Errorf("scope = %v, want %d ids", got, c.want)
		}
	}
}
