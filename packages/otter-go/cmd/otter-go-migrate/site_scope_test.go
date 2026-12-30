package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// inventorySeed puts a row, a rack, assets, a cable and an alert at sites
// E1 and W1, and a subnet with addresses in each fabric. Everything at W1
// or in fabric B has "west" in its name. "stray" is an asset of W1 in the
// rack of E1, as moves between sites used to leave behind.
const inventorySeed = `
CREATE FUNCTION pg_temp.id(n text) RETURNS uuid LANGUAGE sql AS $$ SELECT md5(n)::uuid $$;
CREATE TEMP TABLE side (n text, site uuid, fabric uuid, net text);
INSERT INTO side VALUES ('east', '` + siteEast + `', '` + fabricA + `', '10.1.0.0/24'),
                        ('west', '` + siteWest + `', '` + fabricB + `', '10.2.0.0/24');
INSERT INTO buildings (id, site_id, name, code) SELECT pg_temp.id(n||'-building'), site, n, n FROM side;
INSERT INTO rooms (id, building_id, name, code) SELECT pg_temp.id(n||'-room'), pg_temp.id(n||'-building'), n, n FROM side;
INSERT INTO rows (id, room_id, name, code) SELECT pg_temp.id(n||'-row'), pg_temp.id(n||'-room'), n, n FROM side;
INSERT INTO racks (id, site_id, row_id, name, code, u_height)
SELECT pg_temp.id(n||'-rack'), site, pg_temp.id(n||'-row'), n||'-rack', n, 42 FROM side;
INSERT INTO assets (id, site_id, rack_id, name, kind, manufacturer, serial, rack_position_u, rack_units, port_count, lifecycle_state, metadata_json)
SELECT pg_temp.id(n||'-'||a), site, pg_temp.id(n||'-rack'), n||'-'||a, 'switch', 'Acme', n||'-'||a, u, 1, 8, 'active', '{}'
FROM side, (VALUES ('sw1', 1), ('sw2', 2), ('sw3', 3)) v(a, u);
INSERT INTO assets (id, site_id, rack_id, name, kind, rack_position_u, rack_units, lifecycle_state, metadata_json)
SELECT pg_temp.id('west-stray'), site, pg_temp.id('east-rack'), 'west-stray', 'server', 30, 1, 'active', '{}' FROM side WHERE n = 'west';
INSERT INTO cables (id, site_id, a_asset_id, a_port, b_asset_id, b_port, label)
SELECT pg_temp.id(n||'-cable'), site, pg_temp.id(n||'-sw1'), '1', pg_temp.id(n||'-sw2'), '1', n||'-cable' FROM side;
INSERT INTO cables (id, site_id, a_asset_id, a_port, b_asset_id, b_port, label)
VALUES (pg_temp.id('cross-cable'), '` + siteEast + `', pg_temp.id('east-sw3'), '1', pg_temp.id('west-sw3'), '1', 'cross'),
       (pg_temp.id('west-cross-cable'), '` + siteWest + `', pg_temp.id('west-sw3'), '2', pg_temp.id('east-sw3'), '2', 'west-cross');
INSERT INTO alerts (id, site_id, severity, state, dedupe_key, summary, first_seen_at, last_seen_at, labels_json)
SELECT pg_temp.id(n||'-alert'), site, 'major', 'firing', n, n||'-alert', now(), now(), '{}' FROM side;
INSERT INTO alerts (id, severity, state, dedupe_key, summary, first_seen_at, last_seen_at, labels_json)
VALUES (pg_temp.id('no-site-alert'), 'major', 'firing', 'none', 'west-none', now(), now(), '{}');
INSERT INTO vrfs (id, fabric_id, name, is_default) SELECT pg_temp.id(n||'-vrf'), fabric, n||'-vrf', true FROM side;
UPDATE fabrics SET name = 'west-fabric' WHERE id = '` + fabricB + `';
INSERT INTO supernets (id, fabric_id, vrf_id, prefix) SELECT pg_temp.id(n||'-supernet'), fabric, pg_temp.id(n||'-vrf'), net::cidr FROM side;
INSERT INTO subnets (id, supernet_id, fabric_id, vrf_id, prefix)
SELECT pg_temp.id(n||'-subnet'), pg_temp.id(n||'-supernet'), fabric, pg_temp.id(n||'-vrf'), net::cidr FROM side;
INSERT INTO ip_addresses (id, subnet_id, asset_id, address)
VALUES (pg_temp.id('ip-a'), pg_temp.id('east-subnet'), pg_temp.id('east-sw1'), '10.1.0.5'),
       (pg_temp.id('ip-b'), pg_temp.id('west-subnet'), pg_temp.id('east-sw1'), '10.2.0.5');
`

// seeded is the ID inventorySeed gives to a name.
func (e *scopeEnv) seeded(name string) string {
	return e.text(`SELECT md5($1)::uuid::text`, name)
}

// inventory dumps every row the inventory and alert routes can change.
func (e *scopeEnv) inventory() string {
	e.t.Helper()
	var out strings.Builder
	for _, table := range []string{"racks", "assets", "outlets", "cables", "alerts"} {
		out.WriteString(e.text(`SELECT COALESCE(string_agg(x::text, E'\n' ORDER BY x.id), '') FROM ` + table + ` x`))
	}
	return out.String()
}

// siteUser may do everything with inventory and alerts, but only within the
// given scopes. Without scopes there is no limit.
func (e *scopeEnv) siteUser(scopes ...scopeRow) credential {
	e.t.Helper()
	u, _ := e.newUser()
	e.grant(u, e.newRole("inventory:*:*", "alerts:*:*", "dashboards:dashboards:read", "search:search:read"), scopes...)
	return e.session(u)
}

func newInventoryEnv(t *testing.T) *scopeEnv {
	t.Helper()
	e := newScopeEnv(t)
	e.exec(inventorySeed)
	return e
}

type siteCall struct {
	name, method, path, body string
	want                     int
	contains                 string
}

// Someone limited to site E1 can neither change W1 nor link to it, whether
// the foreign item is in the path or in the body. No answer names it.
func TestSiteScopeRefused_Live(t *testing.T) {
	e := newInventoryEnv(t)
	id := e.seeded
	const outside, notHere = "resource is outside your scope", "not found at this site"
	calls := []siteCall{
		// C4
		{"rack in a foreign row", "POST", "/racks", fmt.Sprintf(`{"site_id":%q,"row_id":%q,"name":"n","code":"n"}`, siteEast, id("west-row")), 400, "row " + notHere},
		{"rack in a missing row", "POST", "/racks", fmt.Sprintf(`{"site_id":%q,"row_id":%q,"name":"n","code":"n"}`, siteEast, unused), 400, "row " + notHere},
		{"asset in a foreign rack", "POST", "/assets", fmt.Sprintf(`{"site_id":%q,"rack_id":%q,"name":"n","kind":"server"}`, siteEast, id("west-rack")), 400, "rack " + notHere},
		{"asset on a taken slot of a foreign rack", "POST", "/assets", fmt.Sprintf(`{"site_id":%q,"rack_id":%q,"name":"n","kind":"server","rack_position_u":1}`, siteEast, id("west-rack")), 400, "rack " + notHere},
		{"asset in a missing rack", "POST", "/assets", fmt.Sprintf(`{"site_id":%q,"rack_id":%q,"name":"n","kind":"server","rack_position_u":1}`, siteEast, unused), 400, "rack " + notHere},
		{"asset under a foreign parent", "POST", "/assets", fmt.Sprintf(`{"site_id":%q,"parent_asset_id":%q,"name":"n","kind":"blade"}`, siteEast, id("west-sw1")), 400, "parent asset " + notHere},
		{"asset moved to a foreign rack", "PATCH", "/assets/" + id("east-sw1"), fmt.Sprintf(`{"rack_id":%q}`, id("west-rack")), 400, "rack " + notHere},
		{"slot taken by a foreign asset", "POST", "/assets", fmt.Sprintf(`{"site_id":%q,"rack_id":%q,"name":"n","kind":"server","rack_position_u":30}`, siteEast, id("east-rack")), 409, "an asset at another site (U30, size=1)"},
		{"rack too small for a foreign asset", "PATCH", "/racks/" + id("east-rack"), `{"u_height":20}`, 409, "an asset at another site"},
		// C5
		{"cable to a foreign b-end", "POST", "/cables", fmt.Sprintf(`{"a_asset_id":%q,"b_asset_id":%q}`, id("east-sw1"), id("west-sw1")), 403, outside},
		{"cable from a foreign a-end", "POST", "/cables", fmt.Sprintf(`{"a_asset_id":%q,"b_asset_id":%q}`, id("west-sw1"), id("east-sw1")), 403, outside},
		{"cable to a bad foreign port", "POST", "/cables", fmt.Sprintf(`{"a_asset_id":%q,"b_asset_id":%q,"b_port":"99"}`, id("east-sw1"), id("west-sw1")), 403, outside},
		{"cable to a used foreign port", "POST", "/cables", fmt.Sprintf(`{"a_asset_id":%q,"b_asset_id":%q,"b_port":"1"}`, id("east-sw1"), id("west-sw1")), 403, outside},
		{"port used by a foreign cable", "POST", "/cables", fmt.Sprintf(`{"a_asset_id":%q,"b_asset_id":%q,"a_port":"2"}`, id("east-sw3"), id("east-sw1")), 409, "a-end port 2 is already in use"},
		{"port of the foreign end", "PATCH", "/cables/" + id("cross-cable"), `{"b_port":"3"}`, 403, outside},
		{"own port, foreign end stays", "PATCH", "/cables/" + id("cross-cable"), `{"a_port":"3"}`, 403, outside},
		{"new foreign b-end", "PATCH", "/cables/" + id("east-cable"), fmt.Sprintf(`{"b_asset_id":%q}`, id("west-sw1")), 403, outside},
		{"new foreign a-end", "PATCH", "/cables/" + id("east-cable"), fmt.Sprintf(`{"a_asset_id":%q}`, id("west-sw1")), 403, outside},
		{"label of a foreign cable", "PATCH", "/cables/" + id("west-cable"), `{"label":"n"}`, 403, outside},
		{"foreign cable", "DELETE", "/cables/" + id("west-cable"), "", 403, outside},
		// C7
		{"foreign alert", "POST", "/alerts/" + id("west-alert") + "/ack", `{}`, 403, outside},
		{"alert without a site", "POST", "/alerts/" + id("no-site-alert") + "/ack", `{}`, 403, "not tied to a site: requires global scope"},
		{"missing alert", "POST", "/alerts/" + unused + "/ack", `{}`, 404, "alert not found"},
	}
	before := e.inventory()
	for _, scope := range []scopeRow{{"site", siteEast}, {"organization", orgAcme}} {
		user := e.siteUser(scope)
		for _, c := range calls {
			t.Run(scope.dim+"/"+c.name, func(t *testing.T) {
				rec := e.call(user, c.method, c.path, c.body)
				if rec.Code != c.want || !strings.Contains(rec.Body.String(), c.contains) {
					t.Errorf("%d %s, want %d with %q", rec.Code, rec.Body, c.want, c.contains)
				}
				if strings.Contains(rec.Body.String(), "west") {
					t.Errorf("answer names a foreign item: %s", rec.Body)
				}
				if after := e.inventory(); after != before {
					t.Error("the call changed something")
					before = after
				}
			})
		}
	}
}

// The same routes keep working within the site, on rows that already link
// two sites, and for callers without a limit.
func TestSiteScopeAllowed_Live(t *testing.T) {
	e := newInventoryEnv(t)
	id := e.seeded
	rack, west := id("east-rack"), id("west-rack")
	limited, unlimited := e.siteUser(scopeRow{"site", siteEast}), e.siteUser()
	// An asset of E1 in a rack of W1.
	e.exec(`UPDATE assets SET rack_id = $1 WHERE id = $2`, west, id("east-sw2"))
	cross := fmt.Sprintf(`{"a_asset_id":%q,"a_port":"1","b_asset_id":%q,"b_port":"1","label":"renamed"}`, id("east-sw3"), id("west-sw3"))
	for _, tc := range []struct {
		user credential
		siteCall
	}{
		{limited, siteCall{"rack", "POST", "/racks", fmt.Sprintf(`{"site_id":%q,"row_id":%q,"name":"n","code":"n"}`, siteEast, id("east-row")), 201, ""}},
		{limited, siteCall{"asset", "POST", "/assets", fmt.Sprintf(`{"site_id":%q,"rack_id":%q,"parent_asset_id":%q,"name":"n","kind":"pdu","rack_position_u":10}`, siteEast, rack, id("east-sw1")), 201, ""}},
		{limited, siteCall{"collision at the own site", "POST", "/assets", fmt.Sprintf(`{"site_id":%q,"rack_id":%q,"name":"n","kind":"server","rack_position_u":1}`, siteEast, rack), 409, "east-sw1 (U1, size=1)"}},
		{limited, siteCall{"other field, rack at another site", "PATCH", "/assets/" + id("east-sw2"), `{"hostname":"h"}`, 200, ""}},
		{limited, siteCall{"same rack at another site sent back", "PATCH", "/assets/" + id("east-sw2"), fmt.Sprintf(`{"rack_id":%q,"hostname":"h2"}`, west), 200, ""}},
		{limited, siteCall{"back to a rack at the own site", "PATCH", "/assets/" + id("east-sw2"), fmt.Sprintf(`{"rack_id":%q}`, rack), 200, ""}},
		{limited, siteCall{"out of the rack", "PATCH", "/assets/" + id("east-sw2"), `{"rack_id":null}`, 200, ""}},
		{limited, siteCall{"cable", "POST", "/cables", fmt.Sprintf(`{"a_asset_id":%q,"a_port":"5","b_asset_id":%q,"b_port":"5"}`, id("east-sw1"), id("east-sw2")), 201, ""}},
		{limited, siteCall{"own cable on a used port", "POST", "/cables", fmt.Sprintf(`{"a_asset_id":%q,"a_port":"1","b_asset_id":%q}`, id("east-sw1"), id("east-sw2")), 409, `label=\"east-cable\"`}},
		{limited, siteCall{"form of a cable between sites", "PATCH", "/cables/" + id("cross-cable"), cross, 200, "renamed"}},
		{limited, siteCall{"port", "PATCH", "/cables/" + id("east-cable"), `{"a_port":"7"}`, 200, ""}},
		{limited, siteCall{"delete", "DELETE", "/cables/" + id("east-cable"), "", 204, ""}},
		{limited, siteCall{"alert", "POST", "/alerts/" + id("east-alert") + "/ack", `{}`, 200, `"state":"acknowledged"`}},
		{unlimited, siteCall{"cable between sites", "POST", "/cables", fmt.Sprintf(`{"a_asset_id":%q,"a_port":"6","b_asset_id":%q,"b_port":"6"}`, id("east-sw1"), id("west-sw1")), 201, ""}},
		{unlimited, siteCall{"foreign cable on a used port", "POST", "/cables", fmt.Sprintf(`{"a_asset_id":%q,"a_port":"2","b_asset_id":%q}`, id("east-sw3"), id("east-sw1")), 409, `label=\"west-cross\"`}},
		{unlimited, siteCall{"stray asset is named", "POST", "/assets", fmt.Sprintf(`{"site_id":%q,"rack_id":%q,"name":"n","kind":"server","rack_position_u":30}`, siteEast, rack), 409, "west-stray (U30, size=1)"}},
		{unlimited, siteCall{"stray asset keeps the rack tall", "PATCH", "/racks/" + rack, `{"u_height":20}`, 409, "[west-stray]"}},
		{unlimited, siteCall{"asset in a rack at another site", "PATCH", "/assets/" + id("east-sw1"), fmt.Sprintf(`{"rack_id":%q}`, west), 400, "rack not found at this site"}},
		{unlimited, siteCall{"rack in a row at another site", "POST", "/racks", fmt.Sprintf(`{"site_id":%q,"row_id":%q,"name":"n","code":"m"}`, siteEast, id("west-row")), 400, "row not found at this site"}},
		{unlimited, siteCall{"alert without a site", "POST", "/alerts/" + id("no-site-alert") + "/ack", "", 200, ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := e.call(tc.user, tc.method, tc.path, tc.body)
			if rec.Code != tc.want || !strings.Contains(rec.Body.String(), tc.contains) {
				t.Errorf("%d %s, want %d with %q", rec.Code, rec.Body, tc.want, tc.contains)
			}
		})
	}
	if got := e.text(`SELECT string_agg(DISTINCT site_id::text, ' ') FROM audit_log WHERE action IN ('cable.delete', 'alert.ack') AND site_id IS NOT NULL`); got != siteEast {
		t.Errorf("site of the audit rows = %q, want E1", got)
	}
}

// C6: a row that matches an asset outside the caller's scope is refused and
// the asset stays as it is; the other rows are saved.
func TestBulkAssetScope_Live(t *testing.T) {
	e := newInventoryEnv(t)
	id := e.seeded
	row := func(fields string) string {
		return fmt.Sprintf(`{"site_id":%q,"kind":"server","name":"bulk",%s}`, siteEast, fields)
	}
	body := "[" + strings.Join([]string{
		row(`"manufacturer":"Acme","serial":"west-sw1","mgmt_ip":"192.0.2.1"`),
		row(`"manufacturer":"Acme","serial":"east-sw1"`),
		row(`"manufacturer":"Acme","serial":"new"`),
		row(`"serial":"r1","rack_id":"` + id("west-rack") + `"`),
		row(`"serial":"r2","parent_asset_id":"` + id("west-sw1") + `"`),
		row(`"manufacturer":"Acme","serial":"east-sw2","rack_id":"` + id("west-rack") + `"`),
		row(`"serial":"r3","mgmt_protocol":"a text longer than the column"`),
		row(`"serial":"r4","face":"no such face"`),
		row(`"serial":"r5","mount":"Rack"`),
		row(`"serial":"r6","pdu_side":"left"`),
		row(`"serial":"r7","lifecycle_state":"Active"`),
		fmt.Sprintf(`{"site_id":%q,"kind":"Server","name":"bulk"}`, siteEast),
	}, ",") + "]"
	westAssets := func() string {
		return e.text(`SELECT string_agg(a::text, E'\n' ORDER BY id) FROM assets a WHERE site_id = $1`, siteWest)
	}
	before := westAssets()

	rec := e.call(e.siteUser(scopeRow{"site", siteEast}), "POST", "/assets/bulk", body)
	var out struct {
		Inserted, Updated, Failed int
		Errors                    []struct {
			Row   int
			Error string
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := map[int]string{}
	for _, x := range out.Errors {
		got[x.Row] = x.Error
	}
	want := map[int]string{
		0: "manufacturer and serial match an asset at another site, outside your scope", 3: "rack not found at this site", 4: "parent asset not found at this site",
		5: "rack not found at this site", 6: "a value is longer than allowed", 7: "face must be one of front, rear", 8: "mount must be one of rack, vertical-left, vertical-right",
		9: "pdu_side must be one of A, B, C", 10: "lifecycle_state must be one of planned, staged, active, maintenance, decommissioned, retired",
		11: "kind must be one of server, switch, router, pdu, ups, crac, sensor, storage, chassis, blade, other, patch_panel",
	}
	if out.Inserted != 1 || out.Updated != 1 || out.Failed != len(want) || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("inserted %d, updated %d, failed %d, errors %v; want 1, 1, %d, %v", out.Inserted, out.Updated, out.Failed, got, len(want), want)
	}
	if westAssets() != before {
		t.Error("an asset at W1 changed")
	}
	var audited struct {
		Inserted, Updated, Failed int
		SiteIDs                   []string `json:"site_ids"`
		SiteCount                 int      `json:"site_count"`
	}
	if err := json.Unmarshal([]byte(e.text(`SELECT COALESCE(metadata_json::text, '') FROM audit_log WHERE action = 'asset.bulk_upsert' AND success`)), &audited); err != nil {
		t.Errorf("audit row: %v", err)
	}
	slices.Sort(audited.SiteIDs)
	sites := []string{siteEast, siteWest}
	slices.Sort(sites)
	if audited.Inserted != 1 || audited.Updated != 1 || audited.Failed != len(want) || audited.SiteCount != 2 || !slices.Equal(audited.SiteIDs, sites) {
		t.Errorf("audit row = %+v, want the counts of the answer and both sites", audited)
	}

	// Without a limit the match is updated, but stays at its site and in its
	// place, so a rack at the site of the upload is refused.
	unlimited := e.siteUser()
	place := func(serial string) string {
		return e.text(`SELECT concat_ws(' ', rack_id, rack_position_u, rack_units, face, mount) FROM assets WHERE serial = $1`, serial)
	}
	e.exec(`UPDATE assets SET face = 'rear', rack_units = 2 WHERE serial = 'west-sw1'`)
	west := place("west-sw1")
	if rec := e.call(unlimited, "POST", "/assets/bulk", "["+row(`"manufacturer":"Acme","serial":"west-sw1"`)+"]"); !strings.Contains(rec.Body.String(), `"updated":1`) {
		t.Errorf("unlimited: %d %s, want the asset updated", rec.Code, rec.Body)
	}
	if got := place("west-sw1"); got != west {
		t.Errorf("place of the asset at the other site = %q, want %q", got, west)
	}
	if rec := e.call(unlimited, "POST", "/assets/bulk", "["+row(`"manufacturer":"Acme","serial":"east-sw2"`)+"]"); !strings.Contains(rec.Body.String(), `"updated":1`) || place("east-sw2") != "front rack" {
		t.Errorf("same site, no rack: %d %s, place %q, want it out of the rack", rec.Code, rec.Body, place("east-sw2"))
	}
	if rec := e.call(unlimited, "POST", "/assets/bulk", "["+row(`"manufacturer":"Acme","serial":"west-sw2","rack_id":"`+id("east-rack")+`"`)+"]"); !strings.Contains(rec.Body.String(), "manufacturer and serial match an asset at another site, so its rack cannot be changed here") {
		t.Errorf("unlimited: %d %s, want the rack refused", rec.Code, rec.Body)
	}
}

// C10: an address of an asset in scope is shown, its subnet, VRF and fabric
// only when the fabric is in scope too.
func TestAddressScope_Live(t *testing.T) {
	e := newInventoryEnv(t)
	asset := "/dashboards/assets/" + e.seeded("east-sw1")
	subnetB := e.seeded("west-subnet")
	for name, tc := range map[string]struct {
		scopes []scopeRow
		a, b   bool // shows the network of 10.1.0.5, of 10.2.0.5
	}{
		"site":            {[]scopeRow{{"site", siteEast}}, false, false},
		"site and fabric": {[]scopeRow{{"site", siteEast}, {"fabric", fabricA}}, true, false},
		"no limit":        {nil, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			user := e.siteUser(tc.scopes...)
			rec := e.call(user, "GET", asset, "")
			var detail struct {
				IPs []struct {
					Address  string  `json:"address"`
					SubnetID *string `json:"subnet_id"`
				} `json:"ip_addresses"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil || len(detail.IPs) != 2 {
				t.Fatalf("%d %s, want two addresses", rec.Code, rec.Body)
			}
			for _, ip := range detail.IPs {
				want := tc.a
				if ip.Address == "10.2.0.5" {
					want = tc.b
				}
				if (ip.SubnetID != nil) != want {
					t.Errorf("asset page, %s: subnet shown = %v, want %v", ip.Address, ip.SubnetID != nil, want)
				}
			}
			for addr, want := range map[string]bool{"10.1.0.5": tc.a, "10.2.0.5": tc.b} {
				rec := e.call(user, "GET", "/search?q="+addr, "")
				var found struct {
					Results struct{ IPs []map[string]any }
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &found); err != nil || len(found.Results.IPs) != 1 {
					t.Fatalf("search %s: %d %s, want one address", addr, rec.Code, rec.Body)
				}
				ip := found.Results.IPs[0]
				if ip["asset_name"] != "east-sw1" {
					t.Errorf("search %s: asset = %v", addr, ip["asset_name"])
				}
				for _, field := range []string{"subnet_id", "subnet_prefix", "vrf_id", "vrf_name", "fabric_id", "fabric_name"} {
					if (ip[field] != nil) != want {
						t.Errorf("search %s: %s = %v, want it shown = %v", addr, field, ip[field], want)
					}
				}
			}
			if !tc.b && strings.Contains(rec.Body.String(), subnetB) {
				t.Error("asset page names the foreign subnet")
			}
		})
	}
}

// Only a firing alert can be acknowledged: a resolved one stays resolved,
// and the first acknowledgement keeps its name and time.
func TestAckFiringOnly_Live(t *testing.T) {
	e := newInventoryEnv(t)
	first, second := e.siteUser(scopeRow{"site", siteEast}), e.siteUser()
	alert := e.seeded("east-alert")
	row := func() string { return e.text(`SELECT a::text FROM alerts a WHERE id = $1`, alert) }
	ack := func(c credential, want int) {
		t.Helper()
		if rec := e.call(c, "POST", "/alerts/"+alert+"/ack", ""); rec.Code != want {
			t.Errorf("%d %s, want %d", rec.Code, rec.Body, want)
		}
	}
	ack(first, http.StatusOK)
	before := row()
	ack(second, http.StatusConflict)
	if row() != before {
		t.Error("the second acknowledgement changed the alert")
	}
	e.exec(`UPDATE alerts SET state = 'resolved', resolved_at = now() WHERE id = $1`, alert)
	before = row()
	ack(first, http.StatusConflict)
	if row() != before {
		t.Error("acknowledging changed a resolved alert")
	}
}

// Two edits at once: the second was checked against the cable as it was, so
// it must not be saved over the first.
func TestCableUpdateRace_Live(t *testing.T) {
	e := newInventoryEnv(t)
	id := e.seeded
	ctx := context.Background()
	user := e.siteUser(scopeRow{"site", siteEast})
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE cables SET b_asset_id = $1, b_port = '7', updated_at = now() WHERE id = $2`, id("east-sw1"), id("cross-cable")); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- e.call(user, "PATCH", "/cables/"+id("cross-cable"), fmt.Sprintf(`{"b_asset_id":%q}`, id("west-sw3")))
	}()
	waiting := `SELECT count(*)::text FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`
	for deadline := time.Now().Add(10 * time.Second); e.text(waiting) == "0"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the request never waited for the row")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if rec := <-done; rec.Code != http.StatusConflict {
		t.Errorf("%d %s, want 409", rec.Code, rec.Body)
	}
	if got := e.text(`SELECT b_asset_id::text || ' ' || b_port FROM cables WHERE id = $1`, id("cross-cable")); got != id("east-sw1")+" 7" {
		t.Errorf("b-end = %s, want the first edit", got)
	}
}

// The rack page gives the site of each asset, so the move dialog can offer
// racks there even when old data left the asset in a rack elsewhere.
func TestRackDetailAssetSite_Live(t *testing.T) {
	e := newInventoryEnv(t)
	rec := e.call(e.siteUser(), "GET", "/dashboards/racks/"+e.seeded("east-rack"), "")
	var out struct {
		Assets []struct {
			Name   string `json:"name"`
			SiteID string `json:"site_id"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Assets) != 4 {
		t.Fatalf("%d %s, want four assets", rec.Code, rec.Body)
	}
	for _, a := range out.Assets {
		want := siteEast
		if a.Name == "west-stray" {
			want = siteWest
		}
		if a.SiteID != want {
			t.Errorf("%s: site_id = %q, want %s", a.Name, a.SiteID, want)
		}
	}
}

// An asset of another site in the caller's rack shows as a taken slot only:
// not what it is, nor what a PDU of that site is called.
func TestRackDetailRestricted_Live(t *testing.T) {
	e := newInventoryEnv(t)
	id := e.seeded
	e.exec(`INSERT INTO assets (id, site_id, rack_id, name, kind, pdu_side, mount, lifecycle_state, metadata_json)
		SELECT md5(n)::uuid, s::uuid, md5('east-rack')::uuid, n, 'pdu', side::pdu_side, 'vertical-left', 'active', '{}'
		FROM (VALUES ('east-pdu', '` + siteEast + `', 'A'), ('west-pdu', '` + siteWest + `', 'B')) v(n, s, side)`)
	e.exec(`INSERT INTO outlets (id, pdu_asset_id, position, label)
		SELECT md5(p||n)::uuid, md5(p||'-pdu')::uuid, n, p||'-outlet' FROM (VALUES ('east'), ('west')) v(p), generate_series(1, 3) n`)
	// west-sw1 is in another rack.
	e.exec(`INSERT INTO power_connections (id, outlet_id, asset_id, psu_index)
		SELECT gen_random_uuid(), md5(o)::uuid, md5(a)::uuid, psu
		FROM (VALUES ('east1', 'east-sw1', 0), ('west1', 'east-sw1', 1), ('east2', 'west-stray', 0), ('east3', 'west-sw1', 0)) v(o, a, psu)`)
	type rackPage struct {
		Capacity   map[string]any   `json:"capacity"`
		Assets     []map[string]any `json:"assets"`
		PowerChain struct {
			PerAsset map[string]struct {
				Connections []map[string]any `json:"connections"`
				Redundancy  string           `json:"redundancy"`
			} `json:"per_asset"`
			PDUs []map[string]any `json:"pdus"`
		} `json:"power_chain"`
	}
	get := func(c credential) (rackPage, string) {
		t.Helper()
		rec := e.call(c, "GET", "/dashboards/racks/"+id("east-rack"), "")
		var out rackPage
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Assets) != 6 {
			t.Fatalf("%d %s, want six assets", rec.Code, rec.Body)
		}
		return out, rec.Body.String()
	}

	page, body := get(e.siteUser(scopeRow{"site", siteEast}))
	if strings.Contains(body, "west") || strings.Contains(body, siteWest) {
		t.Errorf("answer names a foreign item: %s", body)
	}
	drawn := []string{"id", "rack_position_u", "rack_units", "face", "mount", "restricted"}
	for _, a := range page.Assets {
		foreign := a["id"] == id("west-stray") || a["id"] == id("west-pdu")
		if a["restricted"] != foreign {
			t.Errorf("%v: restricted = %v, want %v", a["id"], a["restricted"], foreign)
		}
		if !foreign {
			continue
		}
		if len(a) != 20 {
			t.Errorf("%d keys, want all 20: %v", len(a), a)
		}
		for k, v := range a {
			if !slices.Contains(drawn, k) && v != nil {
				t.Errorf("%v: %s = %v, want null", a["id"], k, v)
			}
		}
		if a["id"] == id("west-stray") && (a["rack_position_u"] != 30.0 || a["rack_units"] != 1.0 || a["face"] != "front" || a["mount"] != "rack") {
			t.Errorf("place of the foreign asset = %v", a)
		}
	}
	chain := page.PowerChain
	if len(chain.PerAsset) != 4 {
		t.Errorf("power chain of %d assets, want the four at E1", len(chain.PerAsset))
	}
	if len(chain.PDUs) != 1 || chain.PDUs[0]["name"] != "east-pdu" || chain.PDUs[0]["used_outlets"] != 3.0 {
		t.Errorf("PDUs = %v, want only the own one", chain.PDUs)
	}
	sw1 := chain.PerAsset[id("east-sw1")]
	if sw1.Redundancy != "redundant" || len(sw1.Connections) != 2 {
		t.Fatalf("own asset fed from both sides = %+v", sw1)
	}
	for _, c := range sw1.Connections {
		foreign := c["pdu_id"] == id("west-pdu")
		if c["restricted"] != foreign {
			t.Errorf("connection %v, want restricted = %v", c, foreign)
		}
		for _, k := range []string{"pdu_name", "pdu_side", "outlet_id", "outlet_position", "outlet_label"} {
			if (c[k] == nil) != foreign {
				t.Errorf("connection: %s = %v, foreign PDU = %v", k, c[k], foreign)
			}
		}
	}

	all, body := get(e.siteUser())
	for _, a := range all.Assets {
		if a["restricted"] != false || a["name"] == nil {
			t.Errorf("no limit: %v", a)
		}
	}
	if len(all.PowerChain.PDUs) != 2 || len(all.PowerChain.PerAsset) != 7 || !strings.Contains(body, "west-outlet") {
		t.Errorf("no limit: power chain = %+v", all.PowerChain)
	}
	if fmt.Sprint(all.Capacity) != fmt.Sprint(page.Capacity) {
		t.Errorf("capacity %v, without a limit %v", page.Capacity, all.Capacity)
	}
}

// AU-3: the audit row says what a deleted cable connected, why an alert was
// acknowledged and which rack an asset left.
func TestInventoryAuditDetail_Live(t *testing.T) {
	e := newInventoryEnv(t)
	id := e.seeded
	user := e.siteUser(scopeRow{"site", siteEast})
	call := func(method, path, body string, want int) {
		t.Helper()
		if rec := e.call(user, method, path, body); rec.Code != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, rec.Code, rec.Body, want)
		}
	}
	// audited checks one column of the only audit row of an action.
	audited := func(column, action string, want map[string]any) {
		t.Helper()
		var got map[string]any
		if err := json.Unmarshal([]byte(e.text(`SELECT COALESCE(`+column+`::text, '{}') FROM audit_log WHERE action = $1`, action)), &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s of %s = %v, want %v", column, action, got, want)
		}
	}

	call("DELETE", "/cables/"+id("cross-cable"), "", http.StatusNoContent)
	audited("metadata_json", "cable.delete", map[string]any{
		"a_asset_id": id("east-sw3"), "a_port": "1", "b_asset_id": id("west-sw3"), "b_port": "1", "label": "cross"})

	ack := "/alerts/" + id("east-alert") + "/ack"
	for _, note := range []string{strings.Repeat("n", 1001), `a\u0000b`} {
		call("POST", ack, `{"note":"`+note+`"}`, http.StatusBadRequest)
	}
	if got := e.text(`SELECT state::text FROM alerts WHERE id = $1`, id("east-alert")); got != "firing" {
		t.Errorf("alert is %s after a refused note", got)
	}
	call("POST", ack, `{"note":"  fan replaced  "}`, http.StatusOK)
	audited("metadata_json", "alert.ack", map[string]any{"note": "fan replaced"})

	call("PATCH", "/assets/"+id("east-sw1"), `{"rack_id":null}`, http.StatusOK)
	audited("diff_json", "asset.update", map[string]any{"rack_id": map[string]any{"from": id("east-rack"), "to": nil}})
}
