package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

var uuidIn = regexp.MustCompile(`[0-9a-f-]{36}`)

// lirPool creates a pool with a source block and returns its ID.
func (e *scopeEnv) lirPool() string {
	e.t.Helper()
	vrf, pool := uuid.New(), uuid.NewString()
	e.exec(`INSERT INTO vrfs (id, fabric_id, name, is_default) VALUES ($1, $2, 'default', TRUE)`, vrf, fabricA)
	e.exec(`INSERT INTO lir_pools (id, name, slug, ip_family, min_prefix_length, max_prefix_length) VALUES ($1, 'P', 'p', 4, 25, 30)`, pool)
	e.exec(`INSERT INTO supernets (id, fabric_id, vrf_id, prefix, lir_pool_id) VALUES (gen_random_uuid(), $1, $2, '10.20.0.0/22', $3)`, fabricA, vrf, pool)
	return pool
}

func (e *scopeEnv) expect(t *testing.T, cred credential, method, path, body string, want int) string {
	t.Helper()
	rec := e.call(cred, method, path, body)
	if rec.Code != want {
		t.Fatalf("%s %s %s = %d %s, want %d", method, path, body, rec.Code, rec.Body, want)
	}
	return rec.Body.String()
}

// lastDiff returns the diff of the newest audit row, or "" if it has none.
func (e *scopeEnv) lastDiff() string {
	return e.text(`SELECT COALESCE(NULLIF(diff_json::jsonb::text, '{}'), '') FROM audit_log ORDER BY occurred_at DESC LIMIT 1`)
}

// A tenant asks and gives back; only NIC staff decide, however either signed
// in. The tenant holds every capability here, limited to its organization.
func TestDecisionScope_Live(t *testing.T) {
	e := newScopeEnv(t)
	pool := e.lirPool()
	for name, signIn := range e.signIns() {
		t.Run(name, func(t *testing.T) {
			tenant, nic := signIn(orgAcme, "*"), signIn("", "*")
			submit := func() string {
				e.expect(t, tenant, "POST", "/lir/requests", fmt.Sprintf(
					`{"organization_id":%q,"pool_id":%q,"site_id":%q,"ip_family":4,"prefix_length":29,"justification":"x"}`, orgAcme, pool, siteEast), 201)
				return e.text(`SELECT id::text FROM lir_requests ORDER BY created_at DESC LIMIT 1`)
			}
			state := func() string {
				return e.text(`SELECT concat((SELECT string_agg(r::text, ';' ORDER BY id) FROM lir_requests r),
				                             (SELECT string_agg(a::text, ';' ORDER BY id) FROM lir_allocations a),
				                             (SELECT string_agg(n::text, ';' ORDER BY id) FROM nic_registrations n))`)
			}
			decide := func(path, body string) {
				t.Helper()
				before := state()
				refused := e.expect(t, tenant, "POST", path, body, 403)
				if state() != before {
					t.Fatalf("refused POST %s changed something", path)
				}
				id := uuidIn.FindString(path)
				if missing := e.expect(t, tenant, "POST", strings.Replace(path, id, unused, 1), body, 403); missing != refused {
					t.Errorf("POST %s: %s, but for a missing one %s", path, refused, missing)
				}
				e.expect(t, nic, "POST", path, body, 200)
				// COMPLIANCE MAPPING:
				// - NIST 800-53: AU-12 (Audit Record Generation) — one row for the decision, none for the refusal (LIR-10)
				action := map[string]string{
					"lir/requests/approve": "lir.request.approve", "lir/requests/reject": "lir.request.reject",
					"lir/allocations/arin/retry": "lir.allocation.arin.retry", "lir/allocations/return-confirm": "lir.allocation.return-confirm",
					"nic-registrations/approve": "nicreg.approve", "nic-registrations/reject": "nicreg.reject",
				}[strings.Trim(strings.Replace(path, id+"/", "", 1), "/")]
				want := fmt.Sprintf("%s true %s", action, e.last.Subject)
				if action == "nicreg.approve" {
					want += " {" // and console IDs
				}
				if got := e.text(`SELECT COALESCE(string_agg(concat_ws(' ', action, success::text, actor_user_id,
				                         CASE WHEN target_type = 'nic_registration' THEN replace(metadata_json::jsonb::text, ' ', '') END), ';'), '')
				                  FROM audit_log WHERE target_id = $1 AND action = $2`, id, action); !strings.HasPrefix(got, want) || strings.Contains(got, ";") ||
					strings.Contains(got, `"push_to_arin":true`) != (action == "nicreg.approve") {
					t.Errorf("audit rows of POST %s = %q, want one: %q", path, got, want)
				}
			}

			e.expect(t, tenant, "POST", "/lir/requests/"+submit()+"/cancel", "", 200)
			decide("/lir/requests/"+submit()+"/reject", `{"reason":"x"}`)
			request := submit()
			decide("/lir/requests/"+request+"/approve", "")
			allocation := e.text(`SELECT id::text FROM lir_allocations WHERE request_id = $1`, request)
			decide("/lir/allocations/"+allocation+"/arin/retry", "")
			e.expect(t, tenant, "GET", "/lir/requests/"+request, "", 200)
			e.expect(t, tenant, "GET", "/lir/allocations/"+allocation, "", 200)
			e.expect(t, tenant, "POST", "/lir/allocations/"+allocation+"/return-request", `{"reason":"x"}`, 200)
			decide("/lir/allocations/"+allocation+"/return-confirm", "")

			form := func() string {
				user := uuid.New()
				e.exec(`INSERT INTO users (id, email, is_active) VALUES ($1, $2, TRUE)`, user, user.String()+"@example.test")
				id := uuid.NewString()
				e.exec(`INSERT INTO nic_registrations (id, template_type, action_type, organization_id, requester_user_id, status, submitted_at)
				        VALUES ($1, 'network', 'N', $2, $3, 'submitted', NOW())`, id, orgAcme, user)
				return id
			}
			e.expect(t, tenant, "POST", "/nic-registrations/"+form()+"/cancel", "", 200)
			decide("/nic-registrations/"+form()+"/approve", `{"push_to_arin":true}`)
			decide("/nic-registrations/"+form()+"/reject", "")
		})
	}
}

// Someone limited to an organization changes neither its name nor its ARIN
// handle, nor who a site belongs to. Saving a form with the old values works.
func TestOwnerFields_Live(t *testing.T) {
	e := newScopeEnv(t)
	for name, signIn := range e.signIns() {
		t.Run(name, func(t *testing.T) {
			e.exec(`UPDATE organizations SET name = 'Acme', arin_org_id = 'ACME-1' WHERE id = $1`, orgAcme)
			e.exec(`UPDATE sites SET organization_id = $1 WHERE id = $2`, orgAcme, siteEast)
			state := func() string {
				return e.text(`SELECT concat(o.name, ' ', o.arin_org_id, ' ', s.organization_id) FROM organizations o, sites s WHERE o.id = $1 AND s.id = $2`, orgAcme, siteEast)
			}
			limited, unlimited := signIn(orgAcme, "inventory:*:*"), signIn("", "inventory:*:*")
			org, site, old := "/organizations/"+orgAcme, "/sites/"+siteEast, state()
			for _, rq := range []struct{ path, body string }{
				{org, `{"name":"Globex"}`}, {org, `{"name":"Renamed","city":"x"}`}, {org, `{"arin_org_id":"X"}`}, {org, `{"arin_org_id":null}`},
				{site, `{"organization_id":"` + orgGlobex + `"}`}, {site, `{"organization_id":null}`},
			} {
				e.expect(t, limited, "PATCH", rq.path, rq.body, 403)
			}
			e.expect(t, limited, "PATCH", org, `{"name":"Acme","arin_org_id":"ACME-1","city":"moved"}`, 200)
			if got := e.lastDiff(); got != "" {
				t.Errorf("unchanged name and handle: diff = %s", got)
			}
			e.expect(t, limited, "PATCH", site, `{"organization_id":"`+orgAcme+`","name":"moved"}`, 200)
			if got := e.lastDiff(); got != "" {
				t.Errorf("unchanged owner: diff = %s", got)
			}
			if got := state(); got != old {
				t.Errorf("stored %q, want %q", got, old)
			}
			e.expect(t, unlimited, "PATCH", org, `{"name":"Renamed","arin_org_id":null}`, 200)
			if got, want := e.lastDiff(), `{"name": {"new": "Renamed", "old": "Acme"}, "arin_org_id": {"new": null, "old": "ACME-1"}}`; got != want {
				t.Errorf("organization diff = %s, want %s", got, want)
			}
			e.expect(t, unlimited, "PATCH", site, `{"organization_id":"`+orgGlobex+`"}`, 200)
			if got, want := e.lastDiff(), `{"organization_id": {"new": "`+orgGlobex+`", "old": "`+orgAcme+`"}}`; got != want {
				t.Errorf("site diff = %s, want %s", got, want)
			}
			if got := state(); got != "Renamed  "+orgGlobex {
				t.Errorf("unlimited stored %q", got)
			}
		})
	}
}

// A direct limit without a target gives nothing and takes nothing else away.
func TestScopeWithoutTarget_Live(t *testing.T) {
	e := newScopeEnv(t)
	const all = "DUP DUP E1 W1"
	reader := []string{"inventory:sites:read"}
	for _, tc := range []struct {
		name  string
		grant func(uuid.UUID)
		want  string
	}{
		{"only without", func(u uuid.UUID) { e.grant(u, e.newRole(reader...), scopeRow{"site", ""}) }, ""},
		{"* only without", func(u uuid.UUID) { e.grant(u, e.newRole("*"), scopeRow{"organization", ""}) }, ""},
		{"beside a target", func(u uuid.UUID) {
			e.grant(u, e.newRole(reader...), scopeRow{"site", ""}, scopeRow{"site", siteEast})
		}, "E1"},
		{"no scope at all", func(u uuid.UUID) { e.grant(u, e.newRole(reader...)) }, all},
		{"global", func(u uuid.UUID) { e.grant(u, e.newRole(reader...), scopeRow{"global", ""}) }, all},
		{"beside an unlimited *", func(u uuid.UUID) {
			e.grant(u, e.newRole(reader...), scopeRow{"site", ""})
			e.grant(u, e.newRole("*"))
		}, all},
	} {
		user, sub := e.newUser()
		tc.grant(user)
		for path, cred := range map[string]credential{"session": e.session(user), "console": e.console(sub), "API token": e.apiToken(user)} {
			t.Run(tc.name+"/"+path, func(t *testing.T) {
				if got := e.list(t, cred, "/sites", "code"); got != tc.want {
					t.Errorf("sites = %q, want %q", got, tc.want)
				}
			})
		}
		mapped := e.mapRole(e.newRole(reader...), "", "")
		if got := e.list(t, e.session(user, mapped), "/sites", "code"); got != all {
			t.Errorf("%s, with an unlimited mapping: sites = %q, want all", tc.name, got)
		}
	}
}

// When the upgrade took the last administrator's rights, bootstrap-admin
// gives them back, as the upgrade note says.
func TestLockedOutAdministrator_Live(t *testing.T) {
	e := newScopeEnv(t)
	user, _ := e.newUser()
	e.grant(user, e.newRole("*"), scopeRow{"organization", ""})
	e.expect(t, e.session(user), "PATCH", "/organizations/"+orgAcme, `{"name":"x"}`, 404)
	if err := runBootstrapAdmin(context.Background(), e.pool.Config().ConnString(), bootstrapAdminOptions{IdpRoles: stringList{"rescue"}},
		strings.NewReader(""), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	e.expect(t, e.session(user, "rescue"), "PATCH", "/organizations/"+orgAcme, `{"name":"x"}`, 200)
	if got := e.adminsLeft(t); got != "identity provider role rescue" {
		t.Errorf("unlimited administrators = %q", got)
	}
}

// The queries of the upgrade note.
const (
	accessLimitsQuery = "testdata/access-limits-query.sql"
	accessGainedQuery = "testdata/access-gained-query.sql"
	adminsQuery       = "testdata/unlimited-admins-query.sql"
	tokenScopeQuery   = "testdata/token-scope-query.sql"
)

// report runs a query of the note and returns its rows, keyed by the first
// column, as text.
func (e *scopeEnv) report(t *testing.T, file string) map[string][]string {
	t.Helper()
	query, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := e.pool.Query(context.Background(), string(query))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		var row []string
		for _, v := range values {
			if v == nil {
				v = ""
			}
			row = append(row, fmt.Sprint(v))
		}
		out[row[0]] = row[1:]
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func (e *scopeEnv) adminsLeft(t *testing.T) string {
	t.Helper()
	var out []string
	for who := range e.report(t, adminsQuery) {
		out = append(out, who)
	}
	return strings.Join(out, ", ")
}

// The query must predict which decisions the API refuses.
func TestAccessLimitsQuery_Live(t *testing.T) {
	e := newScopeEnv(t)
	decisions := []struct{ code, path string }{
		{"lir:requests:approve", "/lir/requests/" + unused + "/approve"},
		{"lir:requests:reject", "/lir/requests/" + unused + "/reject"},
		{"lir:allocations:return-confirm", "/lir/allocations/" + unused + "/return-confirm"},
		{"lir:allocations:arin-retry", "/lir/allocations/" + unused + "/arin/retry"},
		{"nicreg:requests:approve", "/nic-registrations/" + unused + "/approve"},
		{"nicreg:requests:reject", "/nic-registrations/" + unused + "/reject"},
	}
	const (
		lost   = "lir:allocations:arin-retry, lir:allocations:return-confirm, lir:requests:approve, lir:requests:reject, nicreg:requests:approve, nicreg:requests:reject"
		fields = "inventory:organizations:update, inventory:sites:create, inventory:sites:update, lir:requests:create"
	)
	type sample struct {
		who  string
		cred credential
		want []string // roles without a target, decisions lost, limited changes, tokens; nil for no row
	}
	samples := map[string]sample{}
	direct := func(name string, want []string, codes []string, scopes ...scopeRow) uuid.UUID {
		u, sub := e.newUser()
		role := e.newRole(codes...)
		e.grant(u, role, scopes...)
		if want != nil {
			want[0] = strings.Replace(want[0], "ROLE", role, 1)
		}
		samples["direct, "+name] = sample{"user " + sub + "@example.test", e.session(u), want}
		return u
	}
	mapped := func(name string, want []string, codes []string, dim, target string) {
		u, _ := e.newUser()
		idp := e.mapRole(e.newRole(codes...), dim, target)
		samples["mapped, "+name] = sample{"identity provider role " + idp, e.session(u, idp), want}
	}
	star, acme := []string{"*"}, scopeRow{"organization", orgAcme}
	direct("everything", nil, star)
	direct("everything, global", nil, star, scopeRow{"global", ""})
	direct("everything for Acme", []string{"", lost, fields, ""}, star, acme)
	direct("tenant", []string{"", "", "lir:requests:create", ""}, []string{"lir:requests:create", "lir:requests:read"}, acme)
	direct("reader for Acme", nil, []string{"lir:requests:read", "inventory:sites:read"}, acme)
	direct("requests, unlimited", nil, []string{"lir:requests:create"})
	direct("approver for Acme", []string{"", "lir:requests:approve", "", ""}, []string{"lir:requests:approve"}, acme)
	direct("wildcard approver for a site", []string{"", "lir:requests:approve, nicreg:requests:approve", "", ""}, []string{"*:*:approve"}, scopeRow{"site", siteEast})
	direct("site editor", []string{"", "", "inventory:sites:update", ""}, []string{"inventory:sites:update"}, scopeRow{"region", unused})
	direct("no target", []string{"ROLE: nothing left", lost, fields, ""}, star, scopeRow{"organization", ""})
	direct("no target, unaffected codes", []string{"ROLE: nothing left", "", "", ""}, []string{"dns:zones:read"}, scopeRow{"fabric", ""})
	direct("one with, one without", []string{"ROLE: only its other limits", lost, fields, ""}, star, acme, scopeRow{"site", ""})
	direct("global and one without", nil, star, scopeRow{"global", ""}, scopeRow{"site", ""})
	direct("one invalid, one without", []string{"ROLE: nothing left", "lir:requests:approve", "", ""}, []string{"lir:requests:approve"}, scopeRow{"site", "E1"}, scopeRow{"site", ""})

	// An exact role decides over *, and * over other wildcards, but only for
	// creating sites and naming a site in a request.
	beside := func(name string, want []string, codes []string, limit scopeRow, wide ...string) {
		e.grant(direct(name, want, codes, limit), e.newRole(wide...))
	}
	beside("* limited, wildcard unlimited", []string{"", "", "inventory:sites:create, lir:requests:create", ""}, star, acme, "*:*:*")
	beside("* limited, one module unlimited", []string{"", lost, "inventory:sites:create, lir:requests:create", ""}, star, acme, "inventory:*:*")
	beside("site creator, * unlimited", []string{"", "", "inventory:sites:create", ""}, []string{"inventory:sites:create"}, scopeRow{"enclave", "x"}, "*")
	beside("requester, * unlimited", []string{"", "", "lir:requests:create", ""}, []string{"lir:requests:create"}, acme, "*")
	beside("site creator, invalid target, * unlimited", nil, []string{"inventory:sites:create"}, scopeRow{"site", "E1"}, "*")
	beside("site creator, no target, * unlimited", []string{"ROLE: nothing left", "", "", ""}, []string{"inventory:sites:create"}, scopeRow{"site", ""}, "*")
	beside("same role twice, once unlimited", nil, []string{"inventory:sites:create"}, acme, "inventory:sites:create")
	beside("approver and editor, * unlimited", nil, []string{"lir:requests:approve", "inventory:sites:update", "inventory:organizations:update"}, acme, "*")
	owner := direct("with a token", []string{"", "lir:requests:approve", "", "night job"}, []string{"lir:requests:approve"}, acme)
	token := func(name, more string) {
		e.exec(`INSERT INTO api_tokens (id, name, owner_user_id, token_hash, permission_codes, scope_json, revoked, expires_at)
		        SELECT gen_random_uuid(), $1, $2, gen_random_uuid()::text, '["*"]', '{}', `+more, name, owner)
	}
	token("night job", `FALSE, NULL`)
	token("revoked job", `TRUE, NULL`)
	token("expired job", `FALSE, NOW() - INTERVAL '1 day'`)
	inactive := direct("inactive", nil, star, acme)
	e.exec(`UPDATE users SET is_active = FALSE WHERE id = $1`, inactive)
	mapped("everything", nil, star, "", "")
	mapped("everything, global", nil, star, "global", "")
	mapped("everything for Acme", []string{"", lost, fields, ""}, star, "organization", "Acme")
	mapped("target without dimension", []string{"", lost, fields, ""}, star, "", "Acme")
	mapped("dimension without target", []string{"", lost, fields, ""}, star, "organization", "")

	got := e.report(t, accessLimitsQuery)
	for name, s := range samples {
		t.Run(name, func(t *testing.T) {
			if fmt.Sprint(got[s.who]) != fmt.Sprint(s.want) {
				t.Errorf("row = %q, want %q", got[s.who], s.want)
			}
			delete(got, s.who)
			if strings.HasSuffix(name, "inactive") {
				return // cannot sign in
			}
			e.call(s.cred, "GET", "/organizations", "")
			for _, d := range decisions {
				rec := e.call(s.cred, "POST", d.path, `{"reason":"x"}`)
				refused := strings.Contains(rec.Body.String(), "limited by scope")
				if want := s.want != nil && strings.Contains(s.want[1], d.code); refused != want {
					t.Errorf("%s = %d %s; query says lost %v", d.code, rec.Code, rec.Body, want)
				}
			}
			const update = "inventory:organizations:update"
			e.exec(`UPDATE organizations SET arin_org_id = NULL`)
			changed := e.call(s.cred, "PATCH", "/organizations/"+orgAcme, `{"arin_org_id":"X"}`).Code == http.StatusOK
			limited := s.want != nil && strings.Contains(s.want[2], update)
			if held := auth.HasCapability(e.last.Capabilities, update); changed != (held && !limited) {
				t.Errorf("changed the ARIN handle: %v; held %v, query says limited %v", changed, held, limited)
			}
			// Without a limit, only the database refuses the missing IDs.
			for _, c := range []struct{ code, path, body string }{
				{"inventory:sites:create", "/sites", `{"region_id":"` + unused + `","name":"x","code":"x","enclave":"x","classification":"x"}`},
				{"lir:requests:create", "/lir/requests", `{"organization_id":"` + orgAcme + `","site_id":"` + unused + `","ip_family":4,"prefix_length":29,"justification":"x"}`},
			} {
				rec := e.call(s.cred, "POST", c.path, c.body)
				allowed := auth.HasCapability(e.last.Capabilities, c.code) && !(s.want != nil && strings.Contains(s.want[2], c.code))
				if (rec.Code != http.StatusForbidden) != allowed {
					t.Errorf("%s = %d %s; query says allowed %v", c.code, rec.Code, rec.Body, allowed)
				}
			}
		})
	}
	if len(got) != 0 {
		t.Errorf("unexpected rows: %v", got)
	}
}

// Who can do more after the upgrade: until then, a limited role hid a wider
// one. The probes show what they can do now; the notes of the change say how
// the same probes ended before it.
func TestAccessGainedQuery_Live(t *testing.T) {
	e := newScopeEnv(t)
	request, form, requester := uuid.NewString(), uuid.NewString(), uuid.New()
	e.exec(`INSERT INTO users (id, email, is_active) VALUES ($1, 'asks@example.test', TRUE)`, requester)
	e.exec(`INSERT INTO lir_requests (id, organization_id, requester_user_id, ip_family, prefix_length, justification, status)
	        VALUES ($1, $2, $3, 4, 29, 'x', 'cancelled')`, request, orgGlobex, requester)
	e.exec(`INSERT INTO nic_registrations (id, template_type, action_type, organization_id, requester_user_id, status)
	        VALUES ($1, 'network', 'N', $2, $3, 'cancelled')`, form, orgGlobex, requester)
	const (
		all          = "DUP DUP E1 W1"
		read         = "inventory:sites:read"
		reject       = "lir:requests:reject"
		lirDecisions = "lir:allocations:arin-retry, lir:allocations:return-confirm, lir:requests:approve, lir:requests:reject"
	)
	type role struct {
		codes  []string
		scopes []scopeRow
	}
	type sample struct {
		roles   []role
		gained  string // capabilities; "" for no row
		sites   string // that the user sees now; "-" for no access
		rejects string // which of the other organization's items: lir, nic
	}
	r := func(code string, scopes ...scopeRow) role { return role{[]string{code}, scopes} }
	acme, east, code := scopeRow{"organization", orgAcme}, scopeRow{"site", siteEast}, scopeRow{"site", "E1"}
	samples := map[string]sample{
		"invalid target, * unlimited":          {[]role{r(read, code), r("*")}, read, all, "lir nic"},
		"invalid targets, * unlimited":         {[]role{r(read, code, scopeRow{"region", "West"}), r(read, scopeRow{"fabric", "a"}), r("*")}, read, all, "lir nic"},
		"invalid target, * limited":            {[]role{r(read, code), r("*", east)}, read, "E1", ""},
		"invalid target, wildcard unlimited":   {[]role{r(read, code), r("inventory:*:*")}, read, all, ""},
		"* with invalid target, wildcard":      {[]role{r("*", code), r("inventory:*:*")}, "inventory:*:*", all, ""},
		"both invalid, wildcard":               {[]role{r(read, code), r("*", code), r("*:*:read", east)}, "*:*:read, " + read, "E1", ""},
		"decision limited, * unlimited":        {[]role{r(reject, acme), r("*")}, reject, all, "lir nic"},
		"decision, enclave only, * unlimited":  {[]role{r(reject, scopeRow{"enclave", "x"}), r("*")}, reject, all, "lir nic"},
		"decision invalid target, * unlimited": {[]role{r(reject, code), r("*")}, reject, all, "lir nic"},
		"* limited, module unlimited":          {[]role{r("*", east), r("lir:*:*")}, lirDecisions, "E1", "lir"},
		"form decision limited, * unlimited":   {[]role{r("nicreg:requests:reject", acme), r("*:requests:*")}, "nicreg:requests:reject", "-", "lir nic"},

		"invalid target alone":                {[]role{r(read, code)}, "", "", ""},
		"wider one has no target":             {[]role{r(read, code), r("*", scopeRow{"site", ""})}, "", "", ""},
		"wider one is invalid too":            {[]role{r(read, code), r("*", code)}, "", "", ""},
		"wider one is unrelated":              {[]role{r(read, code), r("dns:*:*")}, "", "", ""},
		"valid target beside the invalid one": {[]role{r(read, code, east), r("*")}, "", "E1", "lir nic"},
		"valid target in another assignment":  {[]role{r(read, code), r(read, east), r("*")}, "", "E1", "lir nic"},
		"no target: was unlimited":            {[]role{r(read, code, scopeRow{"site", ""}), r("*")}, "", all, "lir nic"},
		"valid target of a missing site":      {[]role{r(read, scopeRow{"site", unused}), r("*")}, "", "", "lir nic"},
		"enclave":                             {[]role{r(read, scopeRow{"enclave", "x"}), r("*")}, "", "", "lir nic"},
		"organization by name":                {[]role{r(read, scopeRow{"organization", "Acme"}), r("*")}, "", "", "lir nic"},
		"wildcard with invalid target, *":     {[]role{r("inventory:*:*", code), r("*")}, "", all, "lir nic"},
		"unlimited":                           {[]role{r("*")}, "", all, "lir nic"},
		"decision limited, wider limited":     {[]role{r(reject, acme), r("*", east)}, "", "E1", ""},
		"decision limited and unlimited":      {[]role{r(reject, acme), r(reject), r("*")}, "", all, "lir nic"},
		"decision without a target, *":        {[]role{r(reject, scopeRow{"site", ""}), r("*")}, "", all, "lir nic"},
		"decision wildcard limited, *":        {[]role{r("lir:*:*", acme), r("*")}, "", all, "lir nic"},
	}
	users := map[string]string{}
	creds := map[string]credential{}
	for name, s := range samples {
		user, sub := e.newUser()
		for _, r := range s.roles {
			e.grant(user, e.newRole(r.codes...), r.scopes...)
		}
		users[name], creds[name] = "user "+sub+"@example.test", e.session(user)
	}
	// Not listed: cannot sign in; and mapped roles never hid one another.
	inactive, _ := e.newUser()
	e.grant(inactive, e.newRole(read), code)
	e.grant(inactive, e.newRole("*"))
	e.exec(`UPDATE users SET is_active = FALSE WHERE id = $1`, inactive)
	mapped, _ := e.newUser()
	cred := e.session(mapped, e.mapRole(e.newRole(read), "site", "nowhere"), e.mapRole(e.newRole("*"), "", ""))
	if got := e.list(t, cred, "/sites", "code"); got != all {
		t.Errorf("mapped roles: sites = %q", got)
	}
	owner, sub := e.newUser()
	narrow, wide := e.newRole(read), e.newRole("*")
	e.grant(owner, narrow, code)
	e.grant(owner, wide)
	token := e.apiToken(owner)
	if got := e.list(t, token, "/sites", "code"); got != all {
		t.Errorf("API token: sites = %q", got)
	}

	got := e.report(t, accessGainedQuery)
	if row, want := got["user "+sub+"@example.test"], []string{read, narrow, wide, "t"}; fmt.Sprint(row) != fmt.Sprint(want) {
		t.Errorf("row with a token = %q, want %q", row, want)
	}
	delete(got, "user "+sub+"@example.test")
	for name, s := range samples {
		t.Run(name, func(t *testing.T) {
			var gained string
			if row := got[users[name]]; row != nil {
				gained = row[0]
			}
			delete(got, users[name])
			if gained != s.gained {
				t.Errorf("gained = %q, want %q", gained, s.gained)
			}
			sites := "-"
			if e.call(creds[name], "GET", "/sites", "").Code == http.StatusOK {
				sites = e.list(t, creds[name], "/sites", "code")
			}
			if sites != s.sites {
				t.Errorf("sites = %q, want %q", sites, s.sites)
			}
			var rejects []string
			for what, path := range map[string]string{"lir": "/lir/requests/" + request, "nic": "/nic-registrations/" + form} {
				if e.call(creds[name], "POST", path+"/reject", `{"reason":"x"}`).Code == http.StatusConflict { // cancelled
					rejects = append(rejects, what)
				}
			}
			slices.Sort(rejects)
			if got := strings.Join(rejects, " "); got != s.rejects {
				t.Errorf("rejects %q, want %q", got, s.rejects)
			}
		})
	}
	if len(got) != 0 {
		t.Errorf("unexpected rows: %v", got)
	}
}

func TestUnlimitedAdminsQuery_Live(t *testing.T) {
	e := newScopeEnv(t)
	if got := e.adminsLeft(t); got != "" {
		t.Errorf("administrators = %q, want none", got)
	}
	add := func(role string, scopes ...scopeRow) (uuid.UUID, string) {
		u, sub := e.newUser()
		e.grant(u, role, scopes...)
		return u, "user " + sub + "@example.test"
	}
	star := e.newRole("*")
	add(star, scopeRow{"site", ""})
	add(star, scopeRow{"organization", orgAcme})
	add(e.newRole("admin:*:*"))
	disabled, _ := add(star)
	e.exec(`UPDATE users SET is_active = FALSE WHERE id = $1`, disabled)
	e.mapRole(star, "site", "")
	e.mapRole(star, "", "Acme")
	if got := e.adminsLeft(t); got != "" {
		t.Errorf("administrators = %q, want none", got)
	}
	want := map[string]bool{}
	for _, scopes := range [][]scopeRow{nil, {{"global", ""}}, {{"global", ""}, {"site", ""}}} {
		_, who := add(star, scopes...)
		want[who] = true
	}
	want["identity provider role "+e.mapRole(star, "", "")] = true
	want["identity provider role "+e.mapRole(star, "global", "")] = true
	got := e.report(t, adminsQuery)
	for who := range want {
		if _, ok := got[who]; !ok {
			t.Errorf("missing: %s", who)
		}
	}
	if len(got) != len(want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
}

// Tokens made before scope_json was refused keep working, with the rights of
// their owner. The query lists them.
func TestTokenScopeQuery_Live(t *testing.T) {
	e := newScopeEnv(t)
	owner, sub := e.newUser()
	e.grant(owner, e.newRole("inventory:sites:read", "admin:api-tokens:create"))
	cred := e.apiToken(owner)
	for name, scope := range map[string]string{"empty": `{}`, "null": `null`, "list": `[]`, "one site": `{"site":["` + siteEast + `"]}`} {
		e.exec(`INSERT INTO api_tokens (id, name, owner_user_id, token_hash, permission_codes, scope_json, revoked)
		        VALUES (gen_random_uuid(), $1, $2, gen_random_uuid()::text, '[]', $3::json, FALSE)`, name, owner, scope)
	}
	e.exec(`UPDATE api_tokens SET scope_json = '{"site":["x"]}', name = 'used' WHERE name = 't'`)
	if got := e.list(t, cred, "/sites", "code"); got != "DUP DUP E1 W1" {
		t.Errorf("token with a scope_json sees %q", got)
	}
	got := e.report(t, tokenScopeQuery)
	if len(got) != 2 || got["used"] == nil || got["one site"] == nil || got["used"][0] != sub+"@example.test" {
		t.Errorf("rows = %v", got)
	}
	session := e.session(owner)
	body := `{"name":"new","permission_codes":["inventory:sites:read"],"scope_json":`
	e.expect(t, session, "POST", "/auth/tokens", body+`{"site":["x"]}}`, 400)
	e.expect(t, session, "POST", "/auth/tokens", body+`{}}`, 200)
}

func TestAccessLimitsQueries_SameAsDocs(t *testing.T) {
	doc, err := os.ReadFile("../../../../docs/DEPLOYMENT.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{accessLimitsQuery, accessGainedQuery, adminsQuery, tokenScopeQuery} {
		query, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(doc), "```sql\n"+strings.TrimSpace(string(query))+"\n```") {
			t.Errorf("docs/DEPLOYMENT.md does not have the query of %s", file)
		}
	}
}
