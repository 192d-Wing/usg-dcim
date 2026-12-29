package main

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// The blocks offered for a pool are the ones attach accepts, and only those
// in fabrics the caller can read. Runs as the restricted role dcim_lir.
func TestAvailableSupernets_Live(t *testing.T) {
	db := newLiveDB(t)
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	h := db.router()

	type network struct{ fabric, vrf uuid.UUID }
	fabric := func(name, slug string) network {
		n := network{uuid.New(), uuid.New()}
		db.exec(`INSERT INTO fabrics (id, name, slug, recursive_engine) VALUES ($1, $2, $3, 'coredns')`, n.fabric, name, slug)
		db.exec(`INSERT INTO vrfs (id, fabric_id, name, is_default) VALUES ($1, $2, $3, TRUE)`, n.vrf, n.fabric, slug+"-vrf")
		return n
	}
	block := func(n network, prefix string, name any) string {
		id := uuid.New()
		db.exec(`INSERT INTO supernets (id, fabric_id, vrf_id, prefix, name) VALUES ($1, $2, $3, $4, $5)`, id, n.fabric, n.vrf, prefix, name)
		return id.String()
	}
	east, west := fabric("East Net", "east"), fabric("West_Net", "west")
	landing := network{
		scan[uuid.UUID](db, `SELECT id FROM fabrics WHERE slug = 'lir-unassigned'`),
		scan[uuid.UUID](db, `SELECT v.id FROM vrfs v JOIN fabrics f ON f.id = v.fabric_id WHERE f.slug = 'lir-unassigned' AND v.is_default`),
	}

	user := db.user([]string{"lir:*:*", "ipam:supernets:read"}, uuid.Nil)
	all := bearer(t, user)
	noIPAM := bearer(t, db.user([]string{"lir:*:*"}, uuid.Nil))
	// Unlimited for pools, and one fabric for supernets.
	eastID := db.user([]string{"lir:*:*"}, uuid.Nil)
	role, assignment := uuid.New(), uuid.New()
	db.exec(`INSERT INTO roles (id, name, permission_codes, is_system) VALUES ($1, 'east reader', '["ipam:supernets:read"]', FALSE)`, role)
	db.exec(`INSERT INTO user_roles (id, user_id, role_id) VALUES ($1, $2, $3)`, assignment, eastID, role)
	db.exec(`INSERT INTO role_scopes (id, assignment_id, scope_type, target_id) VALUES (gen_random_uuid(), $1, 'fabric', $2)`, assignment, east.fabric.String())
	eastOnly := bearer(t, eastID)

	v4 := newPool(t, h, all, "v4") // max_prefix_length 30
	v6 := call(t, h, "POST", "/pools", all, `{"name":"v6","slug":"v6","ip_family":6,"min_prefix_length":40,"max_prefix_length":48}`, 201)["id"].(string)

	// 9.0.0.0/8 sorts after 10.0.0.0/8 as text; equal prefixes go by fabric.
	nine := block(east, "9.0.0.0/8", "100% Lab")
	tenWest := block(west, "10.0.0.0/8", nil)
	tenEast := block(east, "10.0.0.0/8", "Core")
	smallest := block(west, "10.1.0.0/30", `a\b`)
	six := block(west, "2600:a40::/32", "Transit")
	block(west, "2001:db8::/49", "too small")
	block(east, "10.2.0.0/31", "too small")
	block(landing, "10.3.0.0/16", "landing")
	owned, pooled := block(east, "10.4.0.0/16", "owned"), block(east, "10.5.0.0/16", "pooled")
	db.exec(`UPDATE supernets SET owner_organization_id = $2 WHERE id = $1`, owned, db.organization("Org"))
	call(t, h, "POST", "/pools/"+v4+"/supernets", all, `{"supernet_id":"`+pooled+`"}`, 204)

	list := func(pool, authorization, query string) map[string]any {
		t.Helper()
		return call(t, h, "GET", "/pools/"+pool+"/available-supernets"+query, authorization, "", 200)
	}
	ids := func(out map[string]any) []string {
		got := []string{}
		for _, item := range out["items"].([]any) {
			got = append(got, item.(map[string]any)["id"].(string))
		}
		return got
	}
	for _, tc := range []struct {
		name, pool, authorization, q string
		want                         []string
	}{
		{"all", v4, all, "", []string{nine, tenEast, tenWest, smallest}},
		{"IPv6", v6, all, "", []string{six}},
		{"one fabric", v4, eastOnly, "", []string{nine, tenEast}},
		{"one fabric, IPv6", v6, eastOnly, "", nil},
		{"one fabric, the other's name", v4, eastOnly, "west", nil},
		{"prefix", v4, all, " 10.0.0.0/8 ", []string{tenEast, tenWest}},
		{"IPv6 prefix, upper case", v6, all, "2600:A40", []string{six}},
		{"name", v4, all, "cORe", []string{tenEast}},
		{"fabric", v4, all, "EAST net", []string{nine, tenEast}},
		{"percent sign", v4, all, "%", []string{nine}},
		{"underscore", v4, all, "_", []string{tenWest, smallest}},
		{"backslash", v4, all, `\`, []string{smallest}},
		{"nothing", v4, all, "nope", nil},
	} {
		out := list(tc.pool, tc.authorization, "?page=1&page_size=20&q="+url.QueryEscape(tc.q))
		if got := ids(out); !slices.Equal(got, tc.want) || out["total"] != float64(len(tc.want)) {
			t.Errorf("%s: total %v, %v, want %v", tc.name, out["total"], got, tc.want)
		}
	}

	item := list(v6, all, "")["items"].([]any)[0].(map[string]any)
	for k, want := range map[string]any{"id": six, "prefix": "2600:a40::/32", "name": "Transit",
		"fabric_id": west.fabric.String(), "fabric_name": "West_Net", "vrf_name": "west-vrf"} {
		if item[k] != want {
			t.Errorf("%s = %v, want %v", k, item[k], want)
		}
	}
	if len(item) != 6 {
		t.Errorf("item = %v, want 6 fields", item)
	}
	if out := list(v4, all, "?page=2&page_size=3"); !slices.Equal(ids(out), []string{smallest}) || out["total"] != 4.0 || out["offset"] != 3.0 {
		t.Errorf("second page: %v", out)
	}

	path := "/pools/" + v4 + "/available-supernets"
	call(t, h, "GET", path, noIPAM, "", 403)
	call(t, h, "GET", path+"?q="+strings.Repeat("a", 101), all, "", 400)
	refused(t, h, "GET", path+"?q=a%00b", all, "", 422, "a value contains a character that cannot be stored")
	refused(t, h, "GET", "/pools/"+uuid.NewString()+"/available-supernets", all, "", 404, "lir pool not found")

	// Attach takes every block offered, and then no block is left.
	for _, id := range ids(list(v4, all, "")) {
		call(t, h, "POST", "/pools/"+v4+"/supernets", all, `{"supernet_id":"`+id+`"}`, 204)
	}
	if out := list(v4, all, ""); out["total"] != 0.0 {
		t.Errorf("after attaching all: %v", out)
	}
}
