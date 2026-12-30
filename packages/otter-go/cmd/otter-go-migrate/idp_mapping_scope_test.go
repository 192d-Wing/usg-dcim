package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/admin"
	"github.com/usg-dcim/packages/otter-go/internal/alerts"
	"github.com/usg-dcim/packages/otter-go/internal/assets"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/bgp"
	"github.com/usg-dcim/packages/otter-go/internal/cables"
	"github.com/usg-dcim/packages/otter-go/internal/dashboards"
	"github.com/usg-dcim/packages/otter-go/internal/lir"
	"github.com/usg-dcim/packages/otter-go/internal/nicreg"
	"github.com/usg-dcim/packages/otter-go/internal/organization"
	"github.com/usg-dcim/packages/otter-go/internal/racks"
	"github.com/usg-dcim/packages/otter-go/internal/search"
	"github.com/usg-dcim/packages/otter-go/internal/sites"
)

// Fixed IDs, so a mapping can name its target by UUID.
const (
	siteEast = "00000000-0000-4000-8000-0000000000a1"
	siteWest = "00000000-0000-4000-8000-0000000000b1"
	orgAcme  = "00000000-0000-4000-8000-0000000000a2"
	fabricA  = "00000000-0000-4000-8000-0000000000a3"
	fabricB  = "00000000-0000-4000-8000-0000000000b3"
	unused   = "00000000-0000-4000-8000-0000000000ff"
)

// scopeSeed has two regions, organizations and fabrics. Site code DUP is
// used in both regions, which the schema allows.
const scopeSeed = `
INSERT INTO regions (id, name, code) VALUES
  ('00000000-0000-4000-8000-0000000000a4', 'East', 'EAST'), ('00000000-0000-4000-8000-0000000000b4', 'West', 'WEST');
INSERT INTO organizations (id, name, address_line1, city, country, admin_poc_name, admin_poc_email,
                           tech_poc_name, tech_poc_email, abuse_poc_name, abuse_poc_email)
SELECT v.id::uuid, v.name, 'x', 'x', 'US', 'x', 'x', 'x', 'x', 'x', 'x'
FROM (VALUES ('00000000-0000-4000-8000-0000000000a2', 'Acme'), ('00000000-0000-4000-8000-0000000000b2', 'Globex')) v(id, name);
INSERT INTO sites (id, region_id, name, code, organization_id, lifecycle_state, metadata_json)
SELECT v.id::uuid, r.id, v.code, v.code, o.id, 'active', '{}'
FROM (VALUES ('00000000-0000-4000-8000-0000000000a1', 'EAST', 'E1', 'Acme'),
             ('00000000-0000-4000-8000-0000000000b1', 'WEST', 'W1', 'Globex'),
             ('00000000-0000-4000-8000-0000000000a5', 'EAST', 'DUP', NULL),
             ('00000000-0000-4000-8000-0000000000b5', 'WEST', 'DUP', NULL)) v(id, region, code, org)
JOIN regions r ON r.code = v.region LEFT JOIN organizations o ON o.name = v.org;
INSERT INTO site_groups (id, name, kind) VALUES ('00000000-0000-4000-8000-0000000000a6', 'Group E', 'other');
INSERT INTO site_group_memberships (id, site_id, group_id)
VALUES (gen_random_uuid(), '00000000-0000-4000-8000-0000000000a1', '00000000-0000-4000-8000-0000000000a6');
INSERT INTO fabrics (id, name, slug) VALUES
  ('00000000-0000-4000-8000-0000000000a3', 'Fabric A', 'fab-a'), ('00000000-0000-4000-8000-0000000000b3', 'Fabric B', 'fab-b');
INSERT INTO roles (id, name, permission_codes, is_system) VALUES
  (gen_random_uuid(), 'Reader', '["inventory:sites:read","ipam:fabrics:read","lir:requests:read"]', false),
  (gen_random_uuid(), 'WideReader', '["inventory:*:read"]', false),
  (gen_random_uuid(), 'MappingAdmin', '["admin:oidc-mappings:create","admin:oidc-mappings:update"]', false);
INSERT INTO users (id, email, is_active) VALUES (gen_random_uuid(), 'requester@example.test', true);
INSERT INTO lir_requests (id, organization_id, requester_user_id, ip_family, prefix_length, justification)
SELECT gen_random_uuid(), o.id, u.id, 4, 24, o.name FROM organizations o, users u;
`

// scopeEnv serves real handlers behind the real auth middleware, backed by
// a migrated and seeded database.
type scopeEnv struct {
	t       *testing.T
	pool    *pgxpool.Pool
	q       *dbq.Queries
	mint    auth.MintConfig
	key     *ecdsa.PrivateKey
	router  http.Handler
	last    auth.Principal // principal of the last request that passed auth
	counter int
}

func newScopeEnv(t *testing.T) *scopeEnv {
	t.Helper()
	ctx := context.Background()
	dsn := emptyDatabase(t)
	migrateUp(t, dsn)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	e := &scopeEnv{t: t, pool: pool, q: dbq.New(pool), key: key,
		mint: auth.MintConfig{Secret: []byte("test-only"), TTLSecond: 60}}
	e.exec(scopeSeed)

	pub, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "EC", "crv": "P-256", "kid": "k1", "use": "sig", "alg": "ES256",
			"x": b64(pub[1:33]), "y": b64(pub[33:65]),
		}}})
	}))
	t.Cleanup(jwks.Close)
	cache, err := auth.NewJWKSCache(jwks.URL, false)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := auth.NewConsoleVerifier(auth.ConsoleConfig{
		Issuer: "https://console.test", Audience: "dcim", RequiredACRs: []string{"urn:test:cac"}, JWKS: cache,
	})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	bearer := auth.Verifying(log, e.q, auth.VerifierConfig{PrimarySecret: e.mint.Secret})
	r := chi.NewRouter()
	r.Use(auth.Dispatch(auth.ModeBoth, &auth.ConsoleAuth{Log: log, Q: e.q, Verifier: verifier}, bearer))
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			e.last, _ = auth.From(r.Context())
			next.ServeHTTP(w, r)
		})
	})
	(&sites.Handler{Q: e.q, Audit: e.q}).Mount(r)
	(&lir.Handler{Q: e.q, Audit: e.q}).Mount(r)
	admin.NewHandler(pool).Mount(r)
	(&organization.Handler{Q: e.q, Audit: e.q}).Mount(r)
	(&bgp.Handler{Q: e.q}).Mount(r)
	nicreg.NewHandler(e.q, pool, e.q).Mount(r)
	(&auth.Handler{Q: e.q, Mint: e.mint}).Mount(r)
	(&racks.Handler{Q: e.q}).Mount(r)
	(&assets.Handler{Q: e.q, Pool: pool, Audit: e.q}).Mount(r)
	(&cables.Handler{Q: e.q, Audit: e.q}).Mount(r)
	(&alerts.Handler{Q: e.q, Audit: e.q}).Mount(r)
	(&dashboards.Handler{Q: e.q}).Mount(r)
	(&search.Handler{Q: e.q}).Mount(r)
	e.router = r
	return e
}

func (e *scopeEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatal(err)
	}
}

// mapRole maps a new identity provider role to a DCIM role and returns its
// name. It writes the row directly, as mappings saved by older versions
// were not checked. An empty dim or target is stored as NULL.
func (e *scopeEnv) mapRole(role, dim, target string) string {
	e.t.Helper()
	e.counter++
	name := fmt.Sprintf("dcim:test-%d", e.counter)
	e.exec(`INSERT INTO oidc_role_mappings (id, idp_role, dcim_role_id, scope_dimension, scope_target)
	        SELECT gen_random_uuid(), $1, id, NULLIF($3, '')::scope_type, NULLIF($4, '') FROM roles WHERE name = $2`,
		name, role, dim, target)
	return name
}

// newUser creates an account signed in through the identity provider.
func (e *scopeEnv) newUser() (uuid.UUID, string) {
	e.t.Helper()
	sub := uuid.NewString()
	u, err := e.q.CreateOidcUser(context.Background(), dbq.CreateOidcUserParams{Email: sub + "@example.test", SsoSubject: &sub})
	if err != nil {
		e.t.Fatal(err)
	}
	return u.ID, sub
}

// assign gives a user a role directly, limited to one site when site is set.
func (e *scopeEnv) assign(user uuid.UUID, role, site string) {
	e.t.Helper()
	e.exec(`WITH a AS (INSERT INTO user_roles (id, user_id, role_id)
	                   SELECT gen_random_uuid(), $1, id FROM roles WHERE name = $2 RETURNING id)
	        INSERT INTO role_scopes (id, assignment_id, scope_type, target_id)
	        SELECT gen_random_uuid(), id, 'site', $3::text FROM a WHERE $3::text <> ''`, user, role, site)
}

// credential authenticates requests in one of the supported ways.
type credential func() http.Header

func (e *scopeEnv) session(user uuid.UUID, idpRoles ...string) credential {
	return func() http.Header {
		tok, _, err := auth.Mint(e.mint, user, idpRoles, false)
		if err != nil {
			e.t.Fatal(err)
		}
		return http.Header{"Authorization": {"Bearer " + tok}}
	}
}

func (e *scopeEnv) console(sub string, idpRoles ...string) credential {
	return func() http.Header {
		now := time.Now()
		tok := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
			"iss": "https://console.test", "aud": "dcim", "sub": sub, "acr": "urn:test:cac",
			"roles": idpRoles, "sid": "s", "jti": uuid.NewString(),
			"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(time.Minute).Unix(),
		})
		tok.Header["typ"], tok.Header["kid"] = "console-assertion+jwt", "k1"
		s, err := tok.SignedString(e.key)
		if err != nil {
			e.t.Fatal(err)
		}
		return http.Header{auth.ConsoleAssertionHeader: {s}, auth.CSRFHeader: {"1"}}
	}
}

// apiToken issues a token for reading sites, owned by user.
func (e *scopeEnv) apiToken(user uuid.UUID) credential {
	e.t.Helper()
	raw := "dcim_" + uuid.NewString()
	if _, err := e.q.CreateApiToken(context.Background(), dbq.CreateApiTokenParams{
		Name: "t", OwnerUserID: user, TokenHash: auth.HashAPIToken(raw),
		PermissionCodes: []byte(`["inventory:sites:read"]`), ScopeJson: []byte(`{}`),
	}); err != nil {
		e.t.Fatal(err)
	}
	return func() http.Header { return http.Header{"Authorization": {"Bearer " + raw}} }
}

func (e *scopeEnv) call(c credential, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range c() {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

// list returns one field of every item on a list endpoint, sorted.
func (e *scopeEnv) list(t *testing.T, c credential, path, field string) string {
	t.Helper()
	rec := e.call(c, "GET", path, "")
	var page struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body)
	}
	var out []string
	for _, item := range page.Items {
		out = append(out, fmt.Sprint(item[field]))
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// reach is a mapping's scope and everything its users should then reach.
type reach struct {
	name, dim, target string
	sites, orgs       string
	fabrics           string // of "A B"
	enclave, class    string // label the scope must match, or "any"
}

// checkLists compares what the API returns with what tc allows.
func (e *scopeEnv) checkLists(t *testing.T, cred credential, tc reach) {
	t.Helper()
	if got := e.list(t, cred, "/sites", "code"); got != tc.sites {
		t.Errorf("sites = %q, want %q", got, tc.sites)
	}
	if got := e.list(t, cred, "/lir/requests", "justification"); got != tc.orgs {
		t.Errorf("LIR requests = %q, want %q", got, tc.orgs)
	}
	wantCode := http.StatusForbidden
	if strings.Contains(tc.sites, "W1") {
		wantCode = http.StatusOK
	}
	if got := e.call(cred, "GET", "/sites/"+siteWest, "").Code; got != wantCode {
		t.Errorf("read of site W1 = %d, want %d", got, wantCode)
	}
}

// checkScope compares the last request's scope with what tc allows, for the
// dimensions checkLists does not cover.
func (e *scopeEnv) checkScope(t *testing.T, tc reach) {
	t.Helper()
	s := auth.FindScope(e.last, "ipam:fabrics:read")
	if s == nil {
		t.Fatal("capability missing")
	}
	for id, name := range map[string]string{fabricA: "A", fabricB: "B"} {
		if got, want := s.FabricMatches(uuid.MustParse(id)), strings.Contains(tc.fabrics, name); got != want {
			t.Errorf("fabric %s in scope = %v, want %v", name, got, want)
		}
	}
	checkLabel(t, "enclave", s.EnclaveMatches, tc.enclave, "enclave-1", "enclave-2", "")
	checkLabel(t, "classification", s.ClassificationMatches, tc.class, "class-1", "class-2", "")
}

// checkLabel expects matches to accept only want, or everything for "any".
func checkLabel(t *testing.T, dim string, matches func(string) bool, want string, labels ...string) {
	t.Helper()
	for _, v := range labels {
		if got, want := matches(v), want == "any" || (v != "" && v == want); got != want {
			t.Errorf("%s %q in scope = %v, want %v", dim, v, got, want)
		}
	}
}

// A mapping's scope must limit what its users reach, on every sign-in path
// that carries identity provider roles. All of these users have no direct
// role, so everything they reach comes from the mapping.
func TestIdpMappingScope_Live(t *testing.T) {
	e := newScopeEnv(t)
	const allSites, allOrgs = "DUP DUP E1 W1", "Acme Globex"
	for _, tc := range []reach{
		{name: "no scope", sites: allSites, orgs: allOrgs, fabrics: "A B", enclave: "any", class: "any"},
		{name: "global", dim: "global", sites: allSites, orgs: allOrgs, fabrics: "A B", enclave: "any", class: "any"},
		{name: "region code", dim: "region", target: "EAST", sites: "DUP E1"},
		{name: "site code", dim: "site", target: "E1", sites: "E1"},
		{name: "site id", dim: "site", target: siteEast, sites: "E1"},
		{name: "site id in upper case", dim: "site", target: strings.ToUpper(siteEast), sites: "E1"},
		{name: "site group name", dim: "site_group", target: "Group E", sites: "E1"},
		{name: "organization name", dim: "organization", target: "Acme", sites: "E1", orgs: "Acme"},
		{name: "organization id", dim: "organization", target: orgAcme, sites: "E1", orgs: "Acme"},
		{name: "fabric slug", dim: "fabric", target: "fab-a", fabrics: "A"},
		{name: "enclave", dim: "enclave", target: "enclave-1", enclave: "enclave-1"},
		{name: "classification", dim: "classification", target: "class-1", class: "class-1"},

		// None of these resolve, so they must reach nothing.
		{name: "unknown region", dim: "region", target: "NORTH"},
		{name: "unknown site", dim: "site", target: "E9"},
		{name: "unknown site id", dim: "site", target: unused},
		{name: "site code used twice", dim: "site", target: "DUP"},
		{name: "unknown site group", dim: "site_group", target: "Group X"},
		{name: "unknown organization", dim: "organization", target: "Initech"},
		{name: "unknown fabric", dim: "fabric", target: "fab-x"},
		{name: "wrong case", dim: "region", target: "east"},
		{name: "dimension without target", dim: "site"},
		{name: "enclave without target", dim: "enclave"},
		{name: "target without dimension", target: "E1"},
	} {
		role := e.mapRole("Reader", tc.dim, tc.target)
		user, sub := e.newUser()
		for path, cred := range map[string]credential{
			"session": e.session(user, role), "console": e.console(sub, role),
		} {
			t.Run(tc.name+"/"+path, func(t *testing.T) {
				e.checkLists(t, cred, tc)
				e.checkScope(t, tc)
			})
		}
	}
}

// A user reaches everything any of their roles allows, whether assigned
// directly or mapped, and whichever wildcard form grants the capability.
func TestIdpMappingScopeUnion_Live(t *testing.T) {
	e := newScopeEnv(t)
	east := e.mapRole("Reader", "site", "E1")
	wideEast := e.mapRole("WideReader", "site", "E1")
	west := e.mapRole("Reader", "site", "W1")
	wideAll := e.mapRole("WideReader", "", "")
	broken := e.mapRole("Reader", "site", "gone")
	for _, tc := range []struct {
		name       string
		direct     string // directly assigned role
		directSite string // its site limit
		mapped     []string
		want       string
	}{
		{"direct only", "Reader", siteWest, nil, "W1"},
		{"direct + mapping", "Reader", siteWest, []string{east}, "E1 W1"},
		{"direct + wildcard mapping", "Reader", siteWest, []string{wideEast}, "E1 W1"},
		{"direct wildcard + mapping", "WideReader", siteWest, []string{east}, "E1 W1"},
		{"direct + unresolved mapping", "Reader", siteWest, []string{broken}, "W1"},
		{"unlimited direct + mapping", "WideReader", "", []string{east}, "DUP DUP E1 W1"},
		{"direct + unlimited mapping", "Reader", siteWest, []string{wideAll}, "DUP DUP E1 W1"},
		{"two mappings", "", "", []string{east, west}, "E1 W1"},
		{"mapping + unlimited wildcard mapping", "", "", []string{east, wideAll}, "DUP DUP E1 W1"},
		{"mapping + unresolved mapping", "", "", []string{east, broken}, "E1"},
		// A direct limit on another capability must not leak into this one.
		{"direct role without the capability", "MappingAdmin", siteWest, []string{east}, "E1"},
	} {
		user, sub := e.newUser()
		if tc.direct != "" {
			e.assign(user, tc.direct, tc.directSite)
		}
		for path, cred := range map[string]credential{
			"session": e.session(user, tc.mapped...), "console": e.console(sub, tc.mapped...),
		} {
			t.Run(tc.name+"/"+path, func(t *testing.T) {
				if got := e.list(t, cred, "/sites", "code"); got != tc.want {
					t.Errorf("sites = %q, want %q", got, tc.want)
				}
			})
		}
	}
}

// checkResolves checks whether sign-in can resolve a mapping's scope.
func (e *scopeEnv) checkResolves(t *testing.T, idpRole, dim string, want bool) {
	t.Helper()
	rows, err := e.q.GetIdpRoleScopedCapabilities(context.Background(), []string{idpRole})
	if err != nil || len(rows) == 0 {
		t.Fatalf("rows = %v, err = %v", rows, err)
	}
	for _, r := range rows {
		if r.ScopeType != dim || (r.TargetID != "") != want {
			t.Errorf("sign-in resolves %+v, want resolved = %v", r, want)
		}
	}
}

// Saving a mapping must accept exactly the targets that sign-in resolves.
func TestIdpMappingScopeSave_Live(t *testing.T) {
	e := newScopeEnv(t)
	user, _ := e.newUser()
	e.assign(user, "MappingAdmin", "")
	e.assign(user, "Reader", "") // mapping a role needs its capabilities
	adminCred := e.session(user)
	var roleID string
	if err := e.pool.QueryRow(context.Background(), `SELECT id::text FROM roles WHERE name = 'Reader'`).Scan(&roleID); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		dim, target string
		ok          bool
	}{
		{"region", "EAST", true}, {"region", "NORTH", false}, {"region", unused, false},
		{"site", "E1", true}, {"site", strings.ToUpper(siteEast), true}, {"site", "DUP", false}, {"site", orgAcme, false},
		{"site_group", "Group E", true}, {"site_group", "E", false},
		{"organization", "Acme", true}, {"organization", orgAcme, true}, {"organization", "acme", false},
		{"fabric", "fab-a", true}, {"fabric", "Fabric A", false},
		{"enclave", "enclave-1", true}, {"enclave", "", false},
		{"classification", "class-1", true}, {"classification", "", false},
	} {
		t.Run(tc.dim+"="+tc.target, func(t *testing.T) {
			name := fmt.Sprintf("saved-%d", i)
			body, _ := json.Marshal(map[string]string{
				"idp_role": name, "dcim_role_id": roleID, "scope_dimension": tc.dim, "scope_target": tc.target,
			})
			want := http.StatusBadRequest
			if tc.ok {
				want = http.StatusCreated
			}
			if rec := e.call(adminCred, "POST", "/admin/oidc-role-mappings", string(body)); rec.Code != want {
				t.Fatalf("save = %d %s, want %d", rec.Code, rec.Body, want)
			}
			if !tc.ok {
				name = e.mapRole("Reader", tc.dim, tc.target) // as an older version could store it
			}
			e.checkResolves(t, name, tc.dim, tc.ok)
		})
	}
}

// An API token acts with its owner's directly assigned roles only. Mapped
// roles are known only while the owner is signed in, so they must neither
// give a token rights nor widen its scope.
func TestIdpMappingScopeApiToken_Live(t *testing.T) {
	e := newScopeEnv(t)
	e.mapRole("Reader", "", "") // unlimited
	for _, tc := range []struct {
		name, direct string
		wantCode     int
		want         string
	}{
		{"mapping only", "", http.StatusForbidden, ""},
		{"direct role on one site", "Reader", http.StatusOK, "W1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user, _ := e.newUser()
			if tc.direct != "" {
				e.assign(user, tc.direct, siteWest)
			}
			cred := e.apiToken(user)
			if got := e.call(cred, "GET", "/sites", "").Code; got != tc.wantCode {
				t.Fatalf("GET /sites = %d, want %d", got, tc.wantCode)
			}
			if tc.wantCode == http.StatusOK {
				if got := e.list(t, cred, "/sites", "code"); got != tc.want {
					t.Errorf("sites = %q, want %q", got, tc.want)
				}
			}
		})
	}
}
