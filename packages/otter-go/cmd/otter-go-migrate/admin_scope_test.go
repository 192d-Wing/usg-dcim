package main

import (
	"context"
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
