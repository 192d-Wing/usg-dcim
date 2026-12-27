package ipam

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

var (
	fabric1, fabric2 = uuid.New(), uuid.New()
	site1, site2     = uuid.New(), uuid.New()
	near, near2      = uuid.New(), uuid.New() // items in fabric1 / site1
	far              = uuid.New()             // an item in fabric2 / site2
	gone             = uuid.New()             // no such item
)

// twoFabricQ places far in fabric2 and site2, and everything else in
// fabric1 and site1.
type twoFabricQ struct{ fakeQ }

func fabricOf(id uuid.UUID) (uuid.UUID, error) {
	switch id {
	case far:
		return fabric2, nil
	case gone:
		return uuid.Nil, pgx.ErrNoRows
	}
	return fabric1, nil
}
func siteOf(id uuid.UUID) (uuid.UUID, error) {
	if id == far {
		return site2, nil
	}
	return site1, nil
}

func (*twoFabricQ) GetFabric(_ context.Context, id uuid.UUID) (dbq.Fabric, error) {
	return dbq.Fabric{ID: id}, nil
}
func (*twoFabricQ) GetVrf(_ context.Context, id uuid.UUID) (dbq.Vrf, error) {
	f, err := fabricOf(id)
	return dbq.Vrf{ID: id, FabricID: f}, err
}
func (*twoFabricQ) GetSupernet(_ context.Context, id uuid.UUID) (dbq.GetSupernetRow, error) {
	f, err := fabricOf(id)
	prefix := "10.0.0.0/8"
	if id == near2 {
		prefix = "192.168.0.0/16"
	}
	return dbq.GetSupernetRow{ID: id, FabricID: f, Prefix: prefix}, err
}
func (*twoFabricQ) GetSupernetVrfAndFabric(_ context.Context, id uuid.UUID) (dbq.GetSupernetVrfAndFabricRow, error) {
	f, err := fabricOf(id)
	return dbq.GetSupernetVrfAndFabricRow{FabricID: f}, err
}
func (*twoFabricQ) GetSubnet(_ context.Context, id uuid.UUID) (dbq.GetSubnetRow, error) {
	f, err := fabricOf(id)
	return dbq.GetSubnetRow{ID: id, FabricID: f, Prefix: "10.1.0.0/24", SiteID: &site2}, err
}
func (*twoFabricQ) GetIPAddress(_ context.Context, id uuid.UUID) (dbq.GetIPAddressRow, error) {
	return dbq.GetIPAddressRow{ID: id}, nil
}
func (*twoFabricQ) GetVrfFabricID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return fabricOf(id)
}
func (*twoFabricQ) GetVrfBgpPeerFabricID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return fabricOf(id)
}
func (*twoFabricQ) GetSubnetFabricID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return fabricOf(id)
}
func (*twoFabricQ) GetIPAddressFabricID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return fabricOf(id)
}
func (*twoFabricQ) GetOverlayFabricID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return fabricOf(id)
}
func (*twoFabricQ) GetVniFabricID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return fabricOf(id)
}
func (*twoFabricQ) GetVtepFabricID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return fabricOf(id)
}
func (*twoFabricQ) GetDhcpServerFabricID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return fabricOf(id)
}
func (*twoFabricQ) GetDhcpScopeTemplate(_ context.Context, id uuid.UUID) (dbq.DhcpScopeTemplate, error) {
	f, err := fabricOf(id)
	return dbq.DhcpScopeTemplate{ID: id, FabricID: f, IPFamily: 4}, err
}
func (*twoFabricQ) GetAssetSiteID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return siteOf(id)
}
func (*twoFabricQ) GetBgpPeerSiteID(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	return siteOf(id)
}

// scopedUser holds everything, limited to fabric1 and site1.
func scopedUser() auth.Principal {
	return auth.Principal{Capabilities: []string{"*"}, Scopes: map[string]auth.Scope{"*": {
		FabricIDs: map[uuid.UUID]struct{}{fabric1: {}},
		SiteIDs:   map[uuid.UUID]struct{}{site1: {}},
	}}}
}

func call(p auth.Principal, method, path, body string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	(&Handler{Q: &twoFabricQ{}}).Mount(r)
	req := httptest.NewRequest(method, "/ipam"+path, strings.NewReader(body))
	req = req.WithContext(auth.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// ids fills in the placeholders used by the tables below.
var ids = strings.NewReplacer(
	"{f1}", fabric1.String(), "{f2}", fabric2.String(), "{s1}", site1.String(), "{s2}", site2.String(),
	"{near}", near.String(), "{near2}", near2.String(), "{far}", far.String(), "{gone}", gone.String())

// Every /ipam route must check a permission: without one the scope
// lookups treat the caller as unrestricted.
func TestEveryRouteRequiresACapability(t *testing.T) {
	r := chi.NewRouter()
	(&Handler{Q: &twoFabricQ{}}).Mount(r)
	n := 0
	err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		n++
		path := strings.TrimPrefix(strings.ReplaceAll(route, "{id}", near.String()), "/ipam")
		if rec := call(auth.Principal{}, method, path, "{}"); rec.Code != http.StatusForbidden ||
			!strings.Contains(rec.Body.String(), "missing_capability") {
			t.Errorf("%s %s: got %d %s", method, route, rec.Code, rec.Body.String())
		}
		return nil
	})
	if err != nil || n < 50 {
		t.Fatalf("walked %d routes, err=%v", n, err)
	}
}

func TestReadsHonorFabricScope(t *testing.T) {
	for _, path := range []string{
		"/vrfs/%", "/supernets/%", "/supernets/%/utilization",
		"/subnets/%", "/subnets/%/utilization", "/addresses/%",
	} {
		for id, want := range map[uuid.UUID]int{near: http.StatusOK, far: http.StatusForbidden} {
			p := strings.ReplaceAll(path, "%", id.String())
			if rec := call(scopedUser(), "GET", p, ""); rec.Code != want {
				t.Errorf("GET %s: got %d, want %d (%s)", path, rec.Code, want, rec.Body.String())
			}
		}
	}
	for id, want := range map[uuid.UUID]int{fabric1: http.StatusOK, fabric2: http.StatusForbidden} {
		if rec := call(scopedUser(), "GET", "/fabrics/"+id.String(), ""); rec.Code != want {
			t.Errorf("GET fabric: got %d, want %d", rec.Code, want)
		}
	}
}

// Links to another fabric or site are refused; the same request with an
// in-scope target gets through, so the refusal is about the target.
func TestLinksHonorScope(t *testing.T) {
	const bad, denied = http.StatusBadRequest, http.StatusForbidden
	cases := []struct {
		name, method, path, body string // TARGET is replaced by the linked id
		ok, outside              string
		want                     int
	}{
		{"supernet vrf", "POST", "/supernets", `{"fabric_id":"{f1}","vrf_id":"TARGET","prefix":"10.0.0.0/8"}`, "{near}", "{far}", bad},
		{"supernet missing vrf", "POST", "/supernets", `{"fabric_id":"{f1}","vrf_id":"TARGET","prefix":"10.0.0.0/8"}`, "{near}", "{gone}", bad},
		{"supernet site", "POST", "/supernets", `{"fabric_id":"{f1}","vrf_id":"{near}","prefix":"10.0.0.0/8","site_id":"TARGET"}`, "{s1}", "{s2}", denied},
		{"supernet update site", "PATCH", "/supernets/{near}", `{"site_id":"TARGET"}`, "{s1}", "{s2}", denied},
		{"supernet update parent", "PATCH", "/supernets/{near}", `{"parent_supernet_id":"TARGET"}`, "{f1}", "{far}", bad},
		{"supernet own parent", "PATCH", "/supernets/{near}", `{"parent_supernet_id":"TARGET"}`, "{f1}", "{near}", bad},
		{"subnet vni", "POST", "/subnets", `{"supernet_id":"{near}","prefix":"10.1.0.0/24","vni_id":"TARGET"}`, "{near}", "{far}", bad},
		{"subnet site", "POST", "/subnets", `{"supernet_id":"{near}","prefix":"10.1.0.0/24","site_id":"TARGET"}`, "{s1}", "{s2}", denied},
		{"subnet update vni", "PATCH", "/subnets/{near}", `{"vni_id":"TARGET"}`, "{near}", "{far}", bad},
		{"subnet update supernet", "PATCH", "/subnets/{near}", `{"supernet_id":"TARGET"}`, "{near}", "{far}", bad},
		{"subnet outside new supernet", "PATCH", "/subnets/{near}", `{"supernet_id":"TARGET"}`, "{near}", "{near2}", bad},
		{"address asset", "POST", "/addresses", `{"subnet_id":"{near}","address":"10.1.0.5","asset_id":"TARGET"}`, "{near}", "{far}", denied},
		{"address update asset", "PATCH", "/addresses/{near}", `{"asset_id":"TARGET"}`, "{near}", "{far}", denied},
		{"overlay vrf", "POST", "/overlays", `{"fabric_id":"{f1}","name":"o","underlay_vrf_id":"TARGET"}`, "{near}", "{far}", bad},
		{"overlay update vrf", "PATCH", "/overlays/{near}", `{"underlay_vrf_id":"TARGET"}`, "{near}", "{far}", bad},
		{"vni vrf", "POST", "/vnis", `{"overlay_id":"{near}","vni":5,"vrf_id":"TARGET"}`, "{near}", "{far}", bad},
		{"vni update vrf", "PATCH", "/vnis/{near}", `{"vrf_id":"TARGET"}`, "{near}", "{far}", bad},
		{"vtep asset", "POST", "/vteps", `{"overlay_id":"{near}","asset_id":"TARGET"}`, "{near}", "{far}", denied},
		{"membership vni", "POST", "/vtep-memberships", `{"vtep_id":"{near}","vni_id":"TARGET"}`, "{near}", "{far}", bad},
		{"vrf peer vrf", "POST", "/vrf-bgp-peers", `{"vrf_id":"TARGET","bgp_peer_id":"{near}","address_family":"x"}`, "{near}", "{far}", denied},
		{"vrf peer peer", "POST", "/vrf-bgp-peers", `{"vrf_id":"{near}","bgp_peer_id":"TARGET","address_family":"x"}`, "{near}", "{far}", denied},
		{"vrf peer update", "PATCH", "/vrf-bgp-peers/TARGET", `{"enabled":false}`, "{near}", "{far}", denied},
		{"vrf peer delete", "DELETE", "/vrf-bgp-peers/TARGET", ``, "{near}", "{far}", denied},
		{"scope subnet", "POST", "/dhcp/servers/{near}/scopes", `{"dhcp_server_id":"{near}","name":"s","ip_family":4,"prefix":"10.1.0.0/24","subnet_id":"TARGET"}`, "{near}", "{far}", bad},
		{"scope template", "POST", "/dhcp/servers/{near}/scopes", `{"dhcp_server_id":"{near}","name":"s","ip_family":4,"prefix":"10.1.0.0/24","template_id":"TARGET"}`, "{near}", "{far}", bad},
	}
	for _, c := range cases {
		send := func(target string) *httptest.ResponseRecorder {
			fill := func(s string) string { return ids.Replace(strings.ReplaceAll(s, "TARGET", target)) }
			return call(scopedUser(), c.method, fill(c.path), fill(c.body))
		}
		if rec := send(c.ok); rec.Code >= 300 {
			t.Errorf("%s in scope: got %d (%s)", c.name, rec.Code, rec.Body.String())
		}
		if rec := send(c.outside); rec.Code != c.want {
			t.Errorf("%s outside: got %d, want %d (%s)", c.name, rec.Code, c.want, rec.Body.String())
		}
	}
}

// An edit form sends the stored site back. That isn't a new link, so it
// must not be refused even when the caller can't see the site.
func TestUnchangedSiteIsNotChecked(t *testing.T) {
	body := ids.Replace(`{"name":"x","site_id":"{s2}"}`)
	if rec := call(scopedUser(), "PATCH", "/subnets/"+near.String(), body); rec.Code != http.StatusOK {
		t.Errorf("got %d (%s)", rec.Code, rec.Body.String())
	}
}

// An unrestricted caller may link any site or asset, but a cross-fabric
// link is still refused.
func TestGlobalCallerLinks(t *testing.T) {
	admin := auth.Principal{Capabilities: []string{"ipam:addresses:update", "ipam:subnets:update"}}
	if rec := call(admin, "PATCH", "/addresses/"+near.String(), ids.Replace(`{"asset_id":"{far}"}`)); rec.Code != http.StatusOK {
		t.Errorf("asset: got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := call(admin, "PATCH", "/subnets/"+near.String(), ids.Replace(`{"vni_id":"{far}"}`)); rec.Code != http.StatusBadRequest {
		t.Errorf("vni: got %d", rec.Code)
	}
}

func TestBulkRowsHonorLinkScope(t *testing.T) {
	for path, row := range map[string]string{
		"/subnets/bulk":   `{"supernet_id":"{near}","prefix":"10.1.0.0/24","vni_id":"{far}"},{"supernet_id":"{near}","prefix":"10.1.0.0/24","site_id":"{s2}"}`,
		"/addresses/bulk": `{"subnet_id":"{near}","address":"10.1.0.5","asset_id":"{far}"},{"subnet_id":"{far}","address":"11.0.0.1"}`,
	} {
		rec := call(scopedUser(), "POST", path, "["+ids.Replace(row)+"]")
		if !strings.Contains(rec.Body.String(), `"inserted":0`) || !strings.Contains(rec.Body.String(), `"failed":2`) {
			t.Errorf("%s: %s", path, rec.Body.String())
		}
		// Errors on another fabric's row must not quote its prefix.
		if strings.Contains(rec.Body.String(), "not contained") {
			t.Errorf("%s leaks a prefix: %s", path, rec.Body.String())
		}
	}
}

type freeSpaceScopeQ struct {
	twoFabricQ
	subnets   dbq.ListSubnetsForFreeSpaceParams
	supernets dbq.ListSupernetsForCarverParams
}

func (q *freeSpaceScopeQ) ListSubnetsForFreeSpace(_ context.Context, a dbq.ListSubnetsForFreeSpaceParams) ([]dbq.ListSubnetsForFreeSpaceRow, error) {
	q.subnets = a
	return nil, nil
}
func (q *freeSpaceScopeQ) ListSupernetsForCarver(_ context.Context, a dbq.ListSupernetsForCarverParams) ([]dbq.ListSupernetsForCarverRow, error) {
	q.supernets = a
	return nil, nil
}

func TestFreeSpacePassesFabricScope(t *testing.T) {
	// A site-only scope reaches no fabric: an empty set, not nil (= all).
	siteOnly := auth.Principal{Capabilities: []string{"*"}, Scopes: map[string]auth.Scope{"*": {SiteIDs: map[uuid.UUID]struct{}{site1: {}}}}}
	for _, c := range []struct {
		p    auth.Principal
		want int
	}{{scopedUser(), 1}, {siteOnly, 0}} {
		q := &freeSpaceScopeQ{}
		r := chi.NewRouter()
		(&Handler{Q: q}).Mount(r)
		for _, path := range []string{"/ipam/free-space/in-subnets", "/ipam/free-space/prefixes?prefix_size=24"} {
			req := httptest.NewRequest("GET", path, nil)
			r.ServeHTTP(httptest.NewRecorder(), req.WithContext(auth.WithPrincipal(req.Context(), c.p)))
		}
		for _, got := range [][]uuid.UUID{q.subnets.ScopeFabricIds, q.supernets.ScopeFabricIds} {
			if got == nil || len(got) != c.want {
				t.Errorf("scope = %v, want %d ids", got, c.want)
			}
		}
	}
}
