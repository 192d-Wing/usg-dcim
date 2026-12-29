package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

// checkGrants tries each way to give another user the role, and expects 403
// unless allowed.
func (e *scopeEnv) checkGrants(t *testing.T, cred credential, other uuid.UUID, roleID string, allowed bool) {
	t.Helper()
	for _, rq := range []struct {
		path, body string
		ok         int
	}{
		{"/admin/assignments", fmt.Sprintf(`{"user_id":%q,"role_id":%q}`, other, roleID), http.StatusCreated},
		{"/admin/oidc-role-mappings", fmt.Sprintf(`{"idp_role":%q,"dcim_role_id":%q}`, uuid.NewString(), roleID), http.StatusCreated},
		{"/admin/users/" + other.String() + "/password", `{"password":"example-long-passphrase-1"}`, http.StatusNoContent},
	} {
		want := http.StatusForbidden
		if allowed {
			want = rq.ok
		}
		if rec := e.call(cred, "POST", rq.path, rq.body); rec.Code != want {
			t.Errorf("POST %s = %d %s, want %d", rq.path, rec.Code, rec.Body, want)
		}
	}
}

// An administrator limited to one site must not be able to lift that limit,
// however they signed in. The same requests work without the limit.
func TestAdminScope_Live(t *testing.T) {
	e := newScopeEnv(t)
	ctx := context.Background()
	e.exec(`INSERT INTO roles (id, name, permission_codes, is_system) VALUES (gen_random_uuid(), 'FullAdmin', '["*"]', true)`)
	var roleID string
	if err := e.pool.QueryRow(ctx, `SELECT id::text FROM roles WHERE name = 'FullAdmin'`).Scan(&roleID); err != nil {
		t.Fatal(err)
	}
	limited, full := e.mapRole("FullAdmin", "site", "E1"), e.mapRole("FullAdmin", "", "")

	direct := func(site string) (uuid.UUID, credential) {
		u, _ := e.newUser()
		e.assign(u, "FullAdmin", site)
		return u, e.session(u)
	}
	mapped := func(idpRole string) (uuid.UUID, credential) {
		u, _ := e.newUser()
		return u, e.session(u, idpRole)
	}
	console := func(idpRole string) (uuid.UUID, credential) {
		u, sub := e.newUser()
		return u, e.console(sub, idpRole)
	}
	token := func(site string) (uuid.UUID, credential) {
		u, _ := direct(site)
		raw := "dcim_" + uuid.NewString()
		if _, err := e.q.CreateApiToken(ctx, dbq.CreateApiTokenParams{Name: "t", OwnerUserID: u,
			TokenHash: auth.HashAPIToken(raw), PermissionCodes: []byte(`["*"]`), ScopeJson: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
		return u, func() http.Header { return http.Header{"Authorization": {"Bearer " + raw}} }
	}
	for _, tc := range []struct {
		name    string
		signIn  func(string) (uuid.UUID, credential)
		arg     string
		allowed bool
	}{
		{"direct role, one site", direct, siteEast, false}, {"direct role", direct, "", true},
		{"mapped role, one site", mapped, limited, false}, {"mapped role", mapped, full, true},
		{"console, one site", console, limited, false}, {"console", console, full, true},
		{"API token, one site", token, siteEast, false}, {"API token", token, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, cred := tc.signIn(tc.arg)
			other, _ := e.newUser()
			e.checkGrants(t, cred, other, roleID, tc.allowed)
			if rec := e.call(cred, "GET", "/admin/users", ""); rec.Code != http.StatusOK {
				t.Errorf("GET /admin/users = %d, want 200", rec.Code)
			}
		})
	}
}

// Saving and removing an assignment change the role and its limits
// together: when one step fails, everything stays as it was.
func TestAssignmentAllOrNothing_Live(t *testing.T) {
	e := newScopeEnv(t)
	e.exec(`INSERT INTO roles (id, name, permission_codes, is_system) VALUES (gen_random_uuid(), 'FullAdmin', '["*"]', true)`)
	adminUser, _ := e.newUser()
	e.assign(adminUser, "FullAdmin", "")
	cred := e.session(adminUser)
	user, _ := e.newUser()
	rows := func(want string) {
		t.Helper()
		var got string
		if err := e.pool.QueryRow(context.Background(), `
			SELECT count(DISTINCT ur.id) || ' roles, ' || count(s.id) || ' limits'
			FROM user_roles ur LEFT JOIN role_scopes s ON s.assignment_id = ur.id WHERE ur.user_id = $1`, user).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("user has %s, want %s", got, want)
		}
	}
	var reader uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `SELECT id FROM roles WHERE name = 'Reader'`).Scan(&reader); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"user_id":%q,"role_id":%q,"scopes":[{"scope_type":"site","target_id":%q},{"scope_type":"fabric","target_id":%q}]}`,
		user, reader, siteEast, fabricA)

	// The first limit is stored, the second one is refused.
	e.exec(`ALTER TABLE role_scopes ADD CONSTRAINT test_refuse CHECK (scope_type::text <> 'fabric')`)
	if rec := e.call(cred, "POST", "/admin/assignments", body); rec.Code < 400 {
		t.Errorf("create with a refused limit = %d, want an error", rec.Code)
	}
	rows("0 roles, 0 limits")
	e.exec(`ALTER TABLE role_scopes DROP CONSTRAINT test_refuse`)

	// Targets that don't exist are refused as well.
	for _, scope := range []string{
		`{"scope_type":"site"}`, `{"scope_type":"site","target_id":""}`, `{"scope_type":"enclave","target_id":" "}`,
		`{"scope_type":"site","target_id":"E1"}`, `{"scope_type":"organization","target_id":"Acme"}`,
		`{"scope_type":"region","target_id":"` + unused + `"}`, `{"scope_type":"site","target_id":"` + unused + `"}`,
		`{"scope_type":"site_group","target_id":"` + unused + `"}`, `{"scope_type":"organization","target_id":"` + unused + `"}`,
		`{"scope_type":"fabric","target_id":"` + unused + `"}`, `{"scope_type":"site","target_id":"` + fabricA + `"}`,
	} {
		bad := fmt.Sprintf(`{"user_id":%q,"role_id":%q,"scopes":[{"scope_type":"site","target_id":%q},%s]}`, user, reader, siteEast, scope)
		if rec := e.call(cred, "POST", "/admin/assignments", bad); rec.Code != http.StatusBadRequest {
			t.Errorf("create with %s = %d, want 400", scope, rec.Code)
		}
	}
	rows("0 roles, 0 limits")

	rec := e.call(cred, "POST", "/admin/assignments", body)
	var created struct {
		ID uuid.UUID `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); rec.Code != http.StatusCreated || err != nil {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	rows("1 roles, 2 limits")

	// The limits can be deleted, the role can not.
	e.exec(`CREATE TABLE test_ref (id uuid REFERENCES user_roles (id))`)
	e.exec(`INSERT INTO test_ref VALUES ($1)`, created.ID)
	if rec := e.call(cred, "DELETE", "/admin/assignments/"+created.ID.String(), ""); rec.Code < 400 {
		t.Errorf("delete of a role still in use = %d, want an error", rec.Code)
	}
	rows("1 roles, 2 limits")

	e.exec(`DROP TABLE test_ref`)
	if rec := e.call(cred, "DELETE", "/admin/assignments/"+created.ID.String(), ""); rec.Code != http.StatusNoContent {
		t.Errorf("delete = %d %s", rec.Code, rec.Body)
	}
	rows("0 roles, 0 limits")
}
