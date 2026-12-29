package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

// Admin records belong to no site, so a limited administrator must not be
// able to change them: each of these requests would lift their own limit or
// act on the whole deployment.
func TestAdminMutations_LimitedVersusUnlimited(t *testing.T) {
	user, role, custom, assignment, mapping := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	region := "region"
	target := "east"
	newFake := func() *fakeQ {
		return &fakeQ{
			setPwRows: 1, deleteRoleRows: 1, oidcDeleteRows: 1,
			getOut: dbq.User{ID: user, IsActive: true},
			roleByID: map[uuid.UUID]dbq.Role{
				role:   {ID: role, Name: "EnterpriseAdmin", PermissionCodes: json.RawMessage(`["*"]`), IsSystem: true},
				custom: {ID: custom, Name: "custom", PermissionCodes: json.RawMessage(`["inventory:sites:read"]`)},
			},
			assignmentByID: map[uuid.UUID]dbq.UserRole{assignment: {ID: assignment, UserID: user, RoleID: role}},
			oidcByID: map[uuid.UUID]dbq.OidcRoleMapping{mapping: {
				ID: mapping, IdpRole: "ops", DcimRoleID: role, ScopeDimension: &region, ScopeTarget: &target}},
		}
	}
	requests := []struct {
		name, method, path, body string
		ok                       int
	}{
		{"create user", "POST", "/admin/users", `{"email":"a@example.test"}`, 201},
		{"update user", "PATCH", "/admin/users/" + user.String(), `{"is_active":false}`, 200},
		{"set password", "POST", "/admin/users/" + user.String() + "/password", `{"password":"example-long-passphrase-1"}`, 204},
		{"create role", "POST", "/admin/roles", `{"name":"r","permission_codes":["inventory:sites:read"]}`, 201},
		{"update role", "PATCH", "/admin/roles/" + custom.String(), `{"permission_codes":["inventory:sites:read"]}`, 200},
		{"delete role", "DELETE", "/admin/roles/" + custom.String(), "", 204},
		{"assign unlimited role", "POST", "/admin/assignments", `{"user_id":"` + user.String() + `","role_id":"` + role.String() + `"}`, 201},
		{"delete assignment", "DELETE", "/admin/assignments/" + assignment.String(), "", 204},
		{"create unlimited mapping", "POST", "/admin/oidc-role-mappings", `{"idp_role":"mine","dcim_role_id":"` + role.String() + `"}`, 201},
		{"remove mapping scope", "PATCH", "/admin/oidc-role-mappings/" + mapping.String(), `{"scope_dimension":null}`, 200},
		{"delete mapping", "DELETE", "/admin/oidc-role-mappings/" + mapping.String(), "", 204},
		{"change DNS settings", "PUT", "/admin/system/dns-settings", `{"recursive_upstreams":["192.0.2.1"]}`, 200},
	}
	site := auth.Scope{SiteIDs: map[uuid.UUID]struct{}{uuid.New(): {}}}
	org := auth.Scope{OrganizationIDs: map[uuid.UUID]struct{}{uuid.New(): {}}}
	callers := []struct {
		name    string
		p       auth.Principal
		allowed bool
	}{
		{"unlimited", auth.Principal{Capabilities: []string{"*"}, Scopes: map[string]auth.Scope{"*": auth.GlobalScope()}}, true},
		{"unlimited with a narrower limited role", auth.Principal{
			Capabilities: []string{"*", "admin:users:update", "admin:oidc-mappings:create"},
			Scopes:       map[string]auth.Scope{"*": auth.GlobalScope(), "admin:users:update": site},
			IdpScopes:    map[string]auth.Scope{"admin:oidc-mappings:create": site}}, true},
		{"unlimited mapped role, limited direct role", auth.Principal{
			Capabilities: []string{"*"},
			Scopes:       map[string]auth.Scope{"*": site},
			IdpScopes:    map[string]auth.Scope{"*": auth.GlobalScope()}}, true},
		{"site-limited *", auth.Principal{Capabilities: []string{"*"}, Scopes: map[string]auth.Scope{"*": site}}, false},
		{"organization-limited admin and more", auth.Principal{
			Capabilities: []string{"admin:*:*", "inventory:*:*"},
			Scopes:       map[string]auth.Scope{"admin:*:*": org, "inventory:*:*": org}}, false},
		{"site-limited mapped role", auth.Principal{Capabilities: []string{"*"}, IdpScopes: map[string]auth.Scope{"*": site}}, false},
	}
	for _, c := range callers {
		for _, rq := range requests {
			t.Run(c.name+"/"+rq.name, func(t *testing.T) {
				req := httptest.NewRequest(rq.method, rq.path, strings.NewReader(rq.body))
				req = req.WithContext(auth.WithPrincipal(req.Context(), c.p))
				rec := httptest.NewRecorder()
				mount(newFake()).ServeHTTP(rec, req)
				want := http.StatusForbidden
				if c.allowed {
					want = rq.ok
				}
				if rec.Code != want {
					t.Errorf("status = %d, want %d (body=%s)", rec.Code, want, rec.Body.String())
				}
			})
		}
	}
}

// Limited administrators keep read access; only changes need no limit.
func TestAdminReads_LimitedAdministratorAllowed(t *testing.T) {
	site := auth.Scope{SiteIDs: map[uuid.UUID]struct{}{uuid.New(): {}}}
	p := auth.Principal{Capabilities: []string{"admin:*:*"}, Scopes: map[string]auth.Scope{"admin:*:*": site}}
	for _, path := range []string{"/admin/users", "/admin/users/" + uuid.NewString() + "/assignments", "/admin/roles",
		"/admin/oidc-role-mappings", "/admin/capabilities/catalog", "/admin/system/dns-settings"} {
		req := httptest.NewRequest("GET", path, nil)
		rec := httptest.NewRecorder()
		mount(&fakeQ{}).ServeHTTP(rec, req.WithContext(auth.WithPrincipal(req.Context(), p)))
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200 (body=%s)", path, rec.Code, rec.Body)
		}
	}
}

// savedGrant reports whether any change that can grant access was saved.
func (f *fakeQ) savedGrant() bool {
	return f.gotAssignmentCreate[0] != uuid.Nil || f.gotOidcCreate.IdpRole != "" ||
		f.gotOidcUpdate.ID != uuid.Nil || f.gotRoleCreate.Name != "" ||
		f.gotRoleUpdate.ID != uuid.Nil || f.gotSetPw.ID != uuid.Nil
}

// checkGrant checks the status, and that a refused change was not saved.
func checkGrant(t *testing.T, f *fakeQ, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Errorf("status = %d, want %d (body=%s)", rec.Code, want, rec.Body)
	}
	if rec.Code >= 400 && f.savedGrant() {
		t.Error("refused change was saved")
	}
}

// An administrator whose admin rights are unlimited may still pass on only
// what they hold without a limit, whatever scope they put on the grant.
func TestAdminGrants_OnlyWhatTheCallerHoldsWithoutLimit(t *testing.T) {
	user, role, mapping := uuid.New(), uuid.New(), uuid.New()
	region, target := "region", "EAST"
	caller := auth.Principal{
		Capabilities: []string{"admin:*:*", "ipam:*:read", "inventory:*:*"},
		Scopes: map[string]auth.Scope{"admin:*:*": auth.GlobalScope(), "ipam:*:read": auth.GlobalScope(),
			"inventory:*:*": {SiteIDs: map[uuid.UUID]struct{}{uuid.New(): {}}}},
	}
	for _, codes := range []struct {
		name, json string
		allowed    bool
	}{
		{"held", `["ipam:fabrics:read","admin:users:read"]`, true},
		{"no capabilities", `[]`, true},
		{"not held", `["ipam:fabrics:read","dns:zones:read"]`, false},
		{"wildcard not held", `["*"]`, false},
		{"held only for one site", `["inventory:sites:read"]`, false},
	} {
		for _, rq := range []struct {
			name, method, path, body string
			ok, refused              int
		}{
			{"assign", "POST", "/admin/assignments", `{"user_id":"USER","role_id":"ROLE"}`, 201, 403},
			{"assign with a scope", "POST", "/admin/assignments",
				`{"user_id":"USER","role_id":"ROLE","scopes":[{"scope_type":"site","target_id":"USER"}]}`, 201, 403},
			{"create mapping", "POST", "/admin/oidc-role-mappings", `{"idp_role":"r","dcim_role_id":"ROLE"}`, 201, 403},
			{"create scoped mapping", "POST", "/admin/oidc-role-mappings",
				`{"idp_role":"r","dcim_role_id":"ROLE","scope_dimension":"region","scope_target":"EAST"}`, 201, 403},
			{"change mapping role", "PATCH", "/admin/oidc-role-mappings/" + mapping.String(), `{"dcim_role_id":"ROLE"}`, 200, 403},
			{"remove mapping scope", "PATCH", "/admin/oidc-role-mappings/" + mapping.String(), `{"scope_dimension":null}`, 200, 403},
			{"change mapping target", "PATCH", "/admin/oidc-role-mappings/" + mapping.String(), `{"scope_target":"EAST"}`, 200, 403},
			{"describe mapping", "PATCH", "/admin/oidc-role-mappings/" + mapping.String(), `{"description":"x"}`, 200, 200},
			{"create role", "POST", "/admin/roles", `{"name":"n","permission_codes":CODES}`, 201, 400},
			{"update role", "PATCH", "/admin/roles/ROLE", `{"permission_codes":CODES}`, 200, 400},
			{"set password", "POST", "/admin/users/USER/password", `{"password":"example-long-passphrase-1"}`, 204, 403},
		} {
			t.Run(codes.name+"/"+rq.name, func(t *testing.T) {
				f := &fakeQ{
					setPwRows: 1,
					roleByID:  map[uuid.UUID]dbq.Role{role: {ID: role, PermissionCodes: json.RawMessage(codes.json)}},
					oidcByID: map[uuid.UUID]dbq.OidcRoleMapping{mapping: {
						ID: mapping, DcimRoleID: role, ScopeDimension: &region, ScopeTarget: &target}},
					scopeMatches: map[string]int64{"region=EAST": 1, "site=" + user.String(): 1},
				}
				if err := json.Unmarshal([]byte(codes.json), &f.userCaps); err != nil {
					t.Fatal(err)
				}
				fill := strings.NewReplacer("USER", user.String(), "ROLE", role.String(), "CODES", codes.json)
				req := httptest.NewRequest(rq.method, fill.Replace(rq.path), strings.NewReader(fill.Replace(rq.body)))
				rec := httptest.NewRecorder()
				mount(f).ServeHTTP(rec, req.WithContext(auth.WithPrincipal(req.Context(), caller)))
				want := rq.refused
				if codes.allowed {
					want = rq.ok
				}
				checkGrant(t, f, rec, want)
			})
		}
	}
}

// If the target user's capabilities can't be read, the password must stay.
func TestSetUserPassword_CapabilityLookupFails(t *testing.T) {
	f := &fakeQ{setPwRows: 1, userCapsErr: errors.New("db down")}
	rec := doReq(t, mount(f), "POST", "/admin/users/"+uuid.NewString()+"/password", []byte(`{"password":"example-long-passphrase-1"}`))
	if rec.Code < 500 || f.gotSetPw.ID != uuid.Nil {
		t.Errorf("status = %d, saved = %v; want 5xx and nothing saved", rec.Code, f.gotSetPw.ID != uuid.Nil)
	}
}
