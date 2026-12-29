package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

const orgGlobex = "00000000-0000-4000-8000-0000000000b2"

// newRole creates a role with the given capabilities and returns its name.
func (e *scopeEnv) newRole(codes ...string) string {
	e.t.Helper()
	name := "role-" + uuid.NewString()
	list, _ := json.Marshal(codes)
	e.exec(`INSERT INTO roles (id, name, permission_codes, is_system) VALUES (gen_random_uuid(), $1, $2::json, false)`, name, string(list))
	return name
}

// scopeRow is one row of role_scopes. An empty target is stored as NULL.
type scopeRow struct{ dim, target string }

// grant gives a user a role directly; without scopes it is unlimited.
func (e *scopeEnv) grant(user uuid.UUID, role string, scopes ...scopeRow) {
	e.t.Helper()
	id := uuid.New()
	e.exec(`INSERT INTO user_roles (id, user_id, role_id) SELECT $1, $2, id FROM roles WHERE name = $3`, id, user, role)
	for _, s := range scopes {
		e.exec(`INSERT INTO role_scopes (id, assignment_id, scope_type, target_id)
		        VALUES (gen_random_uuid(), $1, $2::text::scope_type, NULLIF($3, ''))`, id, s.dim, s.target)
	}
}

// signIns are the ways to sign in someone who holds codes, limited to one
// organization unless org is empty.
func (e *scopeEnv) signIns() map[string]func(org string, codes ...string) credential {
	scopes := func(org string) []scopeRow {
		if org == "" {
			return nil
		}
		return []scopeRow{{"organization", org}}
	}
	mapping := func(org string, codes []string) string {
		if org == "" {
			return e.mapRole(e.newRole(codes...), "", "")
		}
		return e.mapRole(e.newRole(codes...), "organization", org)
	}
	return map[string]func(string, ...string) credential{
		"direct role": func(org string, codes ...string) credential {
			u, _ := e.newUser()
			e.grant(u, e.newRole(codes...), scopes(org)...)
			return e.session(u)
		},
		"mapped role": func(org string, codes ...string) credential {
			u, _ := e.newUser()
			return e.session(u, mapping(org, codes))
		},
		"console": func(org string, codes ...string) credential {
			_, sub := e.newUser()
			return e.console(sub, mapping(org, codes))
		},
		"API token": func(org string, codes ...string) credential {
			u, _ := e.newUser()
			e.grant(u, e.newRole(codes...), scopes(org)...)
			raw := "dcim_" + uuid.NewString()
			list, _ := json.Marshal(codes)
			if _, err := e.q.CreateApiToken(context.Background(), dbq.CreateApiTokenParams{Name: "t", OwnerUserID: u,
				TokenHash: auth.HashAPIToken(raw), PermissionCodes: list, ScopeJson: []byte(`{}`)}); err != nil {
				e.t.Fatal(err)
			}
			return func() http.Header { return http.Header{"Authorization": {"Bearer " + raw}} }
		},
	}
}

func (e *scopeEnv) text(sql string, args ...any) string {
	e.t.Helper()
	var out string
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// Pools belong to no organization: changing one needs an unlimited grant,
// however the caller signed in. Reading does not.
func TestPoolScope_Live(t *testing.T) {
	e := newScopeEnv(t)
	vrf := uuid.New()
	e.exec(`INSERT INTO vrfs (id, fabric_id, name, is_default) VALUES ($1, $2, 'default', TRUE)`, vrf, fabricA)
	n := 0
	for name, signIn := range e.signIns() {
		t.Run(name, func(t *testing.T) {
			n++
			pool, attached, free := uuid.NewString(), uuid.NewString(), uuid.NewString()
			e.exec(`INSERT INTO lir_pools (id, name, slug, ip_family, min_prefix_length, max_prefix_length) VALUES ($1, $2, $2, 4, 25, 30)`, pool, fmt.Sprintf("pool-%d", n))
			e.exec(`INSERT INTO supernets (id, fabric_id, vrf_id, prefix, lir_pool_id) VALUES ($1, $3, $4, $5, $7), ($2, $3, $4, $6, NULL)`,
				attached, free, fabricA, vrf, fmt.Sprintf("10.%d.0.0/24", n), fmt.Sprintf("10.%d.1.0/24", n), pool)
			state := func() string {
				return e.text(`SELECT (SELECT string_agg(p::text, ';' ORDER BY id) FROM lir_pools p) ||
				                      (SELECT string_agg(s::text, ';' ORDER BY id) FROM supernets s)`)
			}
			limited, unlimited := signIn(orgAcme, "lir:*:*"), signIn("", "lir:*:*")
			before := state()
			for _, rq := range []struct {
				method, path, body string
				ok                 int
			}{
				{"POST", "/lir/pools", fmt.Sprintf(`{"name":"new-%d","slug":"new-%d","ip_family":4,"min_prefix_length":25,"max_prefix_length":30}`, n, n), 201},
				{"PATCH", "/lir/pools/" + pool, `{"description":"changed"}`, 200},
				{"POST", "/lir/pools/" + pool + "/supernets", `{"supernet_id":"` + free + `"}`, 204},
				{"DELETE", "/lir/pools/" + pool + "/supernets/" + attached, "", 204},
				{"DELETE", "/lir/pools/" + pool, "", 204},
			} {
				if rec := e.call(limited, rq.method, rq.path, rq.body); rec.Code != http.StatusForbidden {
					t.Errorf("limited: %s %s = %d %s, want 403", rq.method, rq.path, rec.Code, rec.Body)
				}
				if state() != before {
					t.Fatalf("limited: %s %s changed something", rq.method, rq.path)
				}
				if rq.method == "DELETE" && strings.HasSuffix(rq.path, pool) {
					for _, path := range []string{"/lir/pools", "/lir/pools/" + pool, "/lir/pools/" + pool + "/supernets"} {
						if rec := e.call(limited, "GET", path, ""); rec.Code != http.StatusOK {
							t.Errorf("limited: GET %s = %d %s, want 200", path, rec.Code, rec.Body)
						}
					}
				}
				if rec := e.call(unlimited, rq.method, rq.path, rq.body); rec.Code != rq.ok {
					t.Errorf("unlimited: %s %s = %d %s, want %d", rq.method, rq.path, rec.Code, rec.Body, rq.ok)
				}
				before = state()
			}
		})
	}
}

// Someone limited to one organization sees and updates only that one, and
// no answer names another. Without the limit nothing is hidden.
func TestOrganizationScope_Live(t *testing.T) {
	e := newScopeEnv(t)
	e.exec(`UPDATE organizations SET admin_poc_email = lower(name) || '-contact@example.test'`)
	const newOrg = `{"name":"Initech","address_line1":"a","city":"c","country":"US","admin_poc_name":"a","admin_poc_email":"a",
		"tech_poc_name":"t","tech_poc_email":"t","abuse_poc_name":"b","abuse_poc_email":"b"}`
	row := func(id string) string { return e.text(`SELECT o::text FROM organizations o WHERE id = $1`, id) }

	for name, signIn := range e.signIns() {
		t.Run(name+"/limited", func(t *testing.T) {
			cred := signIn(orgAcme, "inventory:organizations:*")
			before := row(orgGlobex)
			for _, rq := range []struct {
				method, path, body string
				want               int
				contains           string
			}{
				{"GET", "/organizations", "", 200, `"total":1,`},
				{"GET", "/organizations?limit=1", "", 200, "acme-contact@example.test"},
				{"GET", "/organizations?limit=1&offset=1", "", 200, `"items":[],"total":1,`},
				{"GET", "/organizations/" + orgAcme, "", 200, "acme-contact@example.test"},
				{"GET", "/organizations/" + orgGlobex, "", 404, "organization not found"},
				{"GET", "/organizations/" + unused, "", 404, "organization not found"},
				{"PATCH", "/organizations/" + orgGlobex, `{"city":"moved"}`, 404, "organization not found"},
				{"PATCH", "/organizations/" + orgAcme, `{"city":"moved"}`, 200, `"city":"moved"`},
				{"POST", "/organizations", newOrg, 403, ""},
				{"DELETE", "/organizations/" + orgGlobex, "", 403, ""},
				{"DELETE", "/organizations/" + orgAcme, "", 403, ""},
			} {
				rec := e.call(cred, rq.method, rq.path, rq.body)
				if rec.Code != rq.want || !strings.Contains(rec.Body.String(), rq.contains) {
					t.Errorf("%s %s = %d %s, want %d with %q", rq.method, rq.path, rec.Code, rec.Body, rq.want, rq.contains)
				}
				if strings.Contains(strings.ToLower(rec.Body.String()), "globex") {
					t.Errorf("%s %s names the other organization: %s", rq.method, rq.path, rec.Body)
				}
			}
			if row(orgGlobex) != before {
				t.Error("the other organization was changed")
			}
		})
		t.Run(name+"/unlimited", func(t *testing.T) {
			cred := signIn("", "inventory:organizations:*")
			if got := e.list(t, cred, "/organizations", "name"); got != "Acme Globex" {
				t.Errorf("organizations = %q", got)
			}
			if rec := e.call(cred, "PATCH", "/organizations/"+orgGlobex, `{"city":"x"}`); rec.Code != http.StatusOK {
				t.Errorf("PATCH = %d %s", rec.Code, rec.Body)
			}
			rec := e.call(cred, "POST", "/organizations", newOrg)
			var created struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &created); rec.Code != http.StatusCreated || err != nil {
				t.Fatalf("POST = %d %s", rec.Code, rec.Body)
			}
			if rec := e.call(cred, "DELETE", "/organizations/"+created.ID, ""); rec.Code != http.StatusNoContent {
				t.Errorf("DELETE = %d %s", rec.Code, rec.Body)
			}
		})
		t.Run(name+"/other capabilities", func(t *testing.T) {
			for _, tc := range []struct{ org, code, want string }{
				{orgAcme, "lir:requests:create", "Acme"},
				{orgAcme, "admin:users:update", "Acme"},
				{"", "admin:users:update", "Acme Globex"},
				{"", "dns:zones:read", ""},
			} {
				if got := e.list(t, signIn(tc.org, tc.code), "/organizations", "name"); got != tc.want {
					t.Errorf("%s limited to %q sees %q, want %q", tc.code, tc.org, got, tc.want)
				}
			}
		})
	}
}

// The queries of the upgrade note: who loses access, and which assignments
// need correcting. TestUpgradeQuery_SameAsDocs compares them with the note.
const (
	upgradeQuery     = "testdata/limited-access-query.sql"
	assignmentsQuery = "testdata/assignment-targets-query.sql"
)

// noTarget ends organizations_seen for someone who is unlimited only because
// a scope of a direct role has no target.
const noTarget = "; UNLIMITED by a scope without a target"

// upgradeRow is what the query reports; the zero value is "no row".
type upgradeRow struct{ poolsLost, orgChangesLimited, seen string }

// checkUpgradeRow compares a reported row with what the API does.
func (e *scopeEnv) checkUpgradeRow(t *testing.T, cred credential, row upgradeRow) {
	t.Helper()
	seen := e.list(t, cred, "/organizations", "name")
	want := ""
	switch reported := strings.TrimSuffix(row.seen, noTarget); reported {
	case "", "all":
		want = "Acme Globex"
	case "NONE":
	default:
		want = strings.ReplaceAll(strings.TrimPrefix(reported, "only: "), ", ", " ")
	}
	if seen != want {
		t.Errorf("sees %q, query says %q", seen, row.seen)
	}
	for _, rq := range []struct {
		code, method, path, limited string
	}{
		// Harmless requests: an allowed caller gets as far as 400, 404 or 422.
		{"lir:pools:create", "POST", "/lir/pools", row.poolsLost},
		{"lir:pools:update", "PATCH", "/lir/pools/" + unused, row.poolsLost},
		{"lir:pools:delete", "DELETE", "/lir/pools/" + unused, row.poolsLost},
		{"inventory:organizations:create", "POST", "/organizations", row.orgChangesLimited},
		{"inventory:organizations:delete", "DELETE", "/organizations/" + unused, row.orgChangesLimited},
	} {
		held := auth.HasCapability(e.last.Capabilities, rq.code)
		lost := slices.Contains(strings.Split(rq.limited, ", "), rq.code)
		if lost && !held {
			t.Errorf("query reports %s, which is not held", rq.code)
		}
		if rec := e.call(cred, rq.method, rq.path, "{}"); (rec.Code == http.StatusForbidden) != (lost || !held) {
			t.Errorf("%s = %d %s; held %v, query says lost %v", rq.code, rec.Code, rec.Body, held, lost)
		}
	}
	const update = "inventory:organizations:update"
	held, limited := auth.HasCapability(e.last.Capabilities, update), strings.Contains(row.orgChangesLimited, update)
	for name, id := range map[string]string{"Acme": orgAcme, "Globex": orgGlobex} {
		want := http.StatusOK
		if !held {
			want = http.StatusForbidden
		} else if limited && !strings.Contains(seen, name) {
			want = http.StatusNotFound
		}
		if rec := e.call(cred, "PATCH", "/organizations/"+id, "{}"); rec.Code != want {
			t.Errorf("update of %s = %d %s, want %d", name, rec.Code, rec.Body, want)
		}
	}
}

// The query in the upgrade note must predict what the API does.
func TestUpgradeQuery_Live(t *testing.T) {
	e := newScopeEnv(t)
	query, err := os.ReadFile(upgradeQuery)
	if err != nil {
		t.Fatal(err)
	}
	const (
		pools      = "lir:pools:create, lir:pools:delete, lir:pools:update"
		orgChanges = "inventory:organizations:create, inventory:organizations:delete, inventory:organizations:update"
	)
	type sample struct {
		name string
		who  string
		cred credential
		want upgradeRow
	}
	var samples []sample
	direct := func(name string, want upgradeRow, codes []string, scopes ...scopeRow) uuid.UUID {
		u, sub := e.newUser()
		e.grant(u, e.newRole(codes...), scopes...)
		samples = append(samples, sample{"direct, " + name, "user " + sub + "@example.test", e.session(u), want})
		return u
	}
	mapped := func(name string, want upgradeRow, codes []string, dim, target string) {
		u, _ := e.newUser()
		idpRole := e.mapRole(e.newRole(codes...), dim, target)
		samples = append(samples, sample{"mapped, " + name, "identity provider role " + idpRole, e.session(u, idpRole), want})
	}
	star, acme := []string{"*"}, scopeRow{"organization", orgAcme}
	none, onlyAcme := upgradeRow{seen: "NONE"}, upgradeRow{seen: "only: Acme"}
	for _, tc := range []struct {
		name        string
		codes       []string
		dim, target string
		want        upgradeRow
	}{
		{"everything", star, "", "", upgradeRow{}},
		{"everything, global scope", star, "global", "", upgradeRow{}},
		{"everything for Acme", star, "organization", orgAcme, upgradeRow{pools, orgChanges, "only: Acme"}},
		{"everything for one site", star, "site", siteEast, upgradeRow{pools, orgChanges, "NONE"}},
		{"LIR for Acme", []string{"lir:*:*"}, "organization", orgAcme, upgradeRow{pools, "", "only: Acme"}},
		{"pools, unlimited", []string{"lir:pools:*"}, "", "", none},
		{"tenant, ID in upper case", []string{"lir:requests:create"}, "organization", strings.ToUpper(orgAcme), onlyAcme},
		{"organization editor", []string{"inventory:organizations:update"}, "organization", orgAcme,
			upgradeRow{"", "inventory:organizations:update", "only: Acme"}},
		{"user administrator", []string{"admin:users:update"}, "", "", upgradeRow{}},
		{"user administrator for Acme", []string{"admin:users:update"}, "organization", orgAcme, onlyAcme},
		{"unrelated right", []string{"dns:zones:read"}, "", "", none},
	} {
		if tc.dim == "" {
			direct(tc.name, tc.want, tc.codes)
		} else {
			direct(tc.name, tc.want, tc.codes, scopeRow{tc.dim, tc.target})
		}
		mapped(tc.name, tc.want, tc.codes, tc.dim, tc.target)
	}
	// Direct roles and mappings treat these differently.
	tenant := []string{"lir:requests:create"}
	direct("name instead of ID", none, tenant, scopeRow{"organization", "Acme"})
	mapped("name instead of ID", onlyAcme, tenant, "organization", "Acme")
	mapped("unknown name", none, tenant, "organization", "Initech")
	mistake := upgradeRow{seen: "all" + noTarget}
	direct("scope without target", mistake, star, scopeRow{"organization", ""})
	direct("site scope without target", mistake, star, scopeRow{"site", ""})
	direct("one scope with a target, one without", mistake, star, acme, scopeRow{"organization", ""})
	direct("pools, scope without target", upgradeRow{seen: "NONE" + noTarget}, []string{"lir:pools:*"}, scopeRow{"organization", ""})
	direct("unrelated right, scope without target", none, []string{"dns:zones:read"}, scopeRow{"organization", ""})
	direct("global scope and one without target", upgradeRow{}, star, scopeRow{"global", ""}, scopeRow{"site", ""})
	mixed := direct("pools for Acme, tenant without target", upgradeRow{pools, "", "all" + noTarget}, []string{"lir:pools:*"}, acme)
	e.grant(mixed, e.newRole(tenant...), scopeRow{"organization", ""})
	unlimitedToo := direct("scope without target and an unlimited role", upgradeRow{}, star, scopeRow{"organization", ""})
	e.grant(unlimitedToo, e.newRole("*:*:*"))
	mapped("scope without target", upgradeRow{pools, orgChanges, "NONE"}, star, "organization", "")
	mapped("target without scope", upgradeRow{pools, orgChanges, "NONE"}, star, "", "Acme")
	// Every spelling of an ID that the API accepts, and one it does not.
	for _, id := range []string{"{" + orgAcme + "}", "urn:uuid:" + orgAcme, "URN:UUID:" + strings.ToUpper(orgAcme), strings.ReplaceAll(orgAcme, "-", "")} {
		direct("ID written "+id, onlyAcme, tenant, scopeRow{"organization", id})
	}
	direct("ID with misplaced hyphens", none, tenant, scopeRow{"organization", strings.Replace(orgAcme, "-", "", 1) + "-"})
	// Codes are compared as text, one segment at a time.
	direct("codes with special characters", none,
		[]string{"lir:(:x", "lir:[", "lir:pools:c.eate", "lir:requests.create", "lir:req*:create", "lir:*", "lir:*:*:*", ""}, acme)
	direct("special characters beside a valid code", onlyAcme, []string{`lir:\\:(`, "lir:requests:create"}, acme)
	// Several scopes and several roles add up.
	direct("two organizations", upgradeRow{seen: "only: Acme, Globex"}, tenant, acme, scopeRow{"organization", orgGlobex})
	both := direct("limited role and an unlimited one", upgradeRow{}, star, acme)
	e.grant(both, e.newRole("*:*:*"))
	inactive := direct("inactive", upgradeRow{}, star, acme)
	e.exec(`UPDATE users SET is_active = FALSE WHERE id = $1`, inactive)

	rows, err := e.pool.Query(context.Background(), string(query))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]upgradeRow{}
	for rows.Next() {
		var who, seen string
		var poolsLost, orgChangesLimited *string
		if err := rows.Scan(&who, &poolsLost, &orgChangesLimited, &seen); err != nil {
			t.Fatal(err)
		}
		r := upgradeRow{seen: seen}
		if poolsLost != nil {
			r.poolsLost = *poolsLost
		}
		if orgChangesLimited != nil {
			r.orgChangesLimited = *orgChangesLimited
		}
		got[who] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, s := range samples {
		t.Run(s.name, func(t *testing.T) {
			if got[s.who] != s.want {
				t.Errorf("row = %+v, want %+v", got[s.who], s.want)
			}
			if s.name == "direct, inactive" {
				return // cannot sign in
			}
			e.checkUpgradeRow(t, s.cred, got[s.who])
		})
		delete(got, s.who)
	}
	if len(got) != 0 {
		t.Errorf("unexpected rows: %v", got)
	}
}

// The second query finds direct scopes that do not limit as intended.
func TestAssignmentTargetsQuery_Live(t *testing.T) {
	e := newScopeEnv(t)
	query, err := os.ReadFile(assignmentsQuery)
	if err != nil {
		t.Fatal(err)
	}
	const notID, unlimited = "not the ID of an organization: matches nothing", "no target: the role is unlimited"
	want := map[string]string{}
	for _, tc := range []struct {
		scope scopeRow
		want  string // suggested ID and problem, or empty for no row
	}{
		{scopeRow{"organization", orgAcme}, ""},
		{scopeRow{"organization", "{" + strings.ToUpper(orgAcme) + "}"}, ""},
		{scopeRow{"organization", strings.ReplaceAll(orgAcme, "-", "")}, ""},
		{scopeRow{"organization", "Acme"}, orgAcme + " " + notID},
		{scopeRow{"organization", "acme"}, "none " + notID},
		{scopeRow{"organization", unused}, "none " + notID},
		{scopeRow{"organization", ""}, "none " + unlimited},
		{scopeRow{"site", ""}, "none " + unlimited},
		{scopeRow{"site", siteEast}, ""},
		{scopeRow{"global", ""}, ""},
	} {
		u, sub := e.newUser()
		e.grant(u, e.newRole("lir:requests:create"), tc.scope)
		if tc.want != "" {
			want[sub+"@example.test"] = tc.scope.dim + " " + tc.want
		}
	}
	rows, err := e.pool.Query(context.Background(), string(query))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var email, role, dim, problem string
		var target *string
		var org *uuid.UUID
		if err := rows.Scan(&email, &role, &dim, &target, &org, &problem); err != nil {
			t.Fatal(err)
		}
		id := "none"
		if org != nil {
			id = org.String()
		}
		got[email] = dim + " " + id + " " + problem
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Errorf("rows = %v\nwant %v", got, want)
	}
}

// Someone who cannot see an ASN's owner cannot clear it, however they signed
// in. Everything else about an ASN stays possible.
func TestAsnOwner_Live(t *testing.T) {
	e := newScopeEnv(t)
	const clearIt, hidden = `{"name":"new","organization_id":null}`, "you cannot see"
	n := 0
	for name, signIn := range e.signIns() {
		limited, unlimited := signIn(orgAcme, "routing:asns:*"), signIn("", "routing:asns:*")
		for _, tc := range []struct {
			name        string
			cred        credential
			owner, body string
			code        int
			contains    string
			after       string
		}{
			{"hidden owner", limited, orgGlobex, clearIt, 409, hidden, "old " + orgGlobex},
			// Not a clear: it reaches the foreign key, which refuses it.
			{"owner that is not an ID", limited, orgGlobex, `{"name":"new","organization_id":"x"}`, 409, "", "old " + orgGlobex},
			{"hidden owner sent unchanged", limited, orgGlobex, `{"name":"new","organization_id":"` + orgGlobex + `"}`, 200, "", "new " + orgGlobex},
			{"hidden owner replaced", limited, orgGlobex, `{"name":"new","organization_id":"` + orgAcme + `"}`, 200, "", "new " + orgAcme},
			{"owner not sent", limited, orgGlobex, `{"name":"new"}`, 200, "", "new " + orgGlobex},
			{"own organization", limited, orgAcme, clearIt, 200, "", "new none"},
			{"no owner", limited, "", clearIt, 200, "", "new none"},
			{"unlimited", unlimited, orgGlobex, clearIt, 200, "", "new none"},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				n++
				id := uuid.NewString()
				e.exec(`INSERT INTO bgp_asns (id, asn, name, kind, organization_id) VALUES ($1, $2, 'old', 'private', NULLIF($3, '')::uuid)`,
					id, 64512+n, tc.owner)
				rec := e.call(tc.cred, "PATCH", "/bgp/asns/"+id, tc.body)
				if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.contains) {
					t.Errorf("PATCH = %d %s, want %d with %q", rec.Code, rec.Body, tc.code, tc.contains)
				}
				if got := e.text(`SELECT name || ' ' || COALESCE(organization_id::text, 'none') FROM bgp_asns WHERE id = $1`, id); got != tc.after {
					t.Errorf("stored %q, want %q", got, tc.after)
				}
			})
		}
		if rec := e.call(limited, "PATCH", "/bgp/asns/"+unused, clearIt); rec.Code != http.StatusNotFound {
			t.Errorf("%s: missing ASN = %d %s, want 404", name, rec.Code, rec.Body)
		}
	}
}

// The upgrade note must carry the tested queries, each in a sql code block,
// the first one between these markers.
func TestUpgradeQuery_SameAsDocs(t *testing.T) {
	const start, end = "<!-- limited-access-query:start -->", "<!-- limited-access-query:end -->"
	doc, err := os.ReadFile("../../../../docs/DEPLOYMENT.md")
	if err != nil {
		t.Fatal(err)
	}
	query, err := os.ReadFile(upgradeQuery)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, foundStart := strings.Cut(string(doc), start)
	block, _, foundEnd := strings.Cut(rest, end)
	if !foundStart || !foundEnd {
		t.Fatalf("docs/DEPLOYMENT.md: put the query between %s and %s", start, end)
	}
	if want := "```sql\n" + strings.TrimSpace(string(query)) + "\n```"; strings.TrimSpace(block) != want {
		t.Errorf("the query in docs/DEPLOYMENT.md differs from %s", upgradeQuery)
	}
	assignments, err := os.ReadFile(assignmentsQuery)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), "```sql\n"+strings.TrimSpace(string(assignments))+"\n```") {
		t.Errorf("docs/DEPLOYMENT.md does not have the query of %s", assignmentsQuery)
	}
}
