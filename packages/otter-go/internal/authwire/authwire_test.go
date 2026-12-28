package authwire

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/admin"
	"github.com/usg-dcim/packages/otter-go/internal/alerts"
	"github.com/usg-dcim/packages/otter-go/internal/assets"
	"github.com/usg-dcim/packages/otter-go/internal/audit"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/bgp"
	"github.com/usg-dcim/packages/otter-go/internal/cables"
	"github.com/usg-dcim/packages/otter-go/internal/collectors"
	"github.com/usg-dcim/packages/otter-go/internal/dashboards"
	"github.com/usg-dcim/packages/otter-go/internal/dns"
	"github.com/usg-dcim/packages/otter-go/internal/ingest"
	"github.com/usg-dcim/packages/otter-go/internal/ipam"
	"github.com/usg-dcim/packages/otter-go/internal/lir"
	"github.com/usg-dcim/packages/otter-go/internal/locations"
	"github.com/usg-dcim/packages/otter-go/internal/nicreg"
	"github.com/usg-dcim/packages/otter-go/internal/notifications"
	"github.com/usg-dcim/packages/otter-go/internal/organization"
	"github.com/usg-dcim/packages/otter-go/internal/power"
	"github.com/usg-dcim/packages/otter-go/internal/racks"
	"github.com/usg-dcim/packages/otter-go/internal/regions"
	"github.com/usg-dcim/packages/otter-go/internal/search"
	"github.com/usg-dcim/packages/otter-go/internal/sites"
	"github.com/usg-dcim/packages/otter-go/internal/stencils"
	"github.com/usg-dcim/packages/otter-go/internal/telemetry"
)

const (
	tIssuer    = "https://console.test"
	tACR       = "urn:test:cac"
	tSecret    = "primary-secret-primary-secret-32"
	tOldSecret = "previous-secret-previous-secret-"
)

var _ Store = (*dbq.Queries)(nil)

// fakeStore has one active account, linked to any sso_subject.
// Unimplemented methods panic through the nil embedded interface.
type fakeStore struct {
	Store
	user dbq.User
}

func (f *fakeStore) GetUserBySsoSubject(context.Context, string) (dbq.User, error) {
	return f.user, nil
}
func (f *fakeStore) GetUser(context.Context, uuid.UUID) (dbq.User, error) { return f.user, nil }
func (f *fakeStore) IsJtiRevoked(context.Context, string) (bool, error)   { return false, nil }
func (f *fakeStore) UpdateUserLastLogin(context.Context, uuid.UUID) error { return nil }
func (f *fakeStore) GetUserCapabilities(context.Context, uuid.UUID) ([]string, error) {
	return []string{"*"}, nil
}
func (f *fakeStore) GetCapabilitiesForIdpRoles(context.Context, []string) ([]string, error) {
	return nil, nil
}
func (f *fakeStore) GetUserScopedCapabilities(context.Context, uuid.UUID) ([]dbq.GetUserScopedCapabilitiesRow, error) {
	return nil, nil
}
func (f *fakeStore) GetApiTokenByHash(context.Context, string) (dbq.ApiToken, error) {
	return dbq.ApiToken{}, pgx.ErrNoRows
}
func (f *fakeStore) InsertAuditLog(context.Context, dbq.InsertAuditLogParams) error { return nil }

func newStore() *fakeStore {
	return &fakeStore{user: dbq.User{ID: uuid.New(), IsActive: true}}
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// cleanEnv unsets every variable Build reads.
func cleanEnv(t *testing.T) {
	for _, k := range []string{
		"DCIM_JWT_SECRET", "DCIM_JWT_OLD_SECRETS", auth.EnvInsecureStub, "OTTER_AUTH_MODE",
		"OTTER_CONSOLE_UPSTREAM_ISSUER", "OTTER_CONSOLE_JWKS_URL", "OTTER_CONSOLE_JWKS_ALLOW_HTTP",
		"OTTER_CONSOLE_JWKS_REFRESH_SECS", "OTTER_CONSOLE_REQUIRED_ACR", "OTTER_CONSOLE_ISSUER",
		"OTTER_CONSOLE_TOOL_ID", "OTTER_CONSOLE_LEEWAY_SECS", "OTTER_CONSOLE_DEV_ACR_ALLOWED",
		"OTTER_CONSOLE_LIR_TOOL_ID",
	} {
		t.Setenv(k, "")
	}
}

// consoleEnv configures console sign-in against a test JWKS server and
// returns a signer for assertions with the given audience.
func consoleEnv(t *testing.T, mode string) func(aud string) string {
	t.Helper()
	cleanEnv(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := key.PublicKey.Bytes() // 04||x||y
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "EC", "crv": "P-256", "kid": "k1", "use": "sig", "alg": "ES256",
			"x": base64.RawURLEncoding.EncodeToString(pub[1:33]),
			"y": base64.RawURLEncoding.EncodeToString(pub[33:65]),
		}}})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OTTER_AUTH_MODE", mode)
	t.Setenv("OTTER_CONSOLE_ISSUER", tIssuer)
	t.Setenv("OTTER_CONSOLE_JWKS_URL", srv.URL)
	t.Setenv("OTTER_CONSOLE_REQUIRED_ACR", " , "+tACR)
	return func(aud string) string {
		now := time.Now()
		tok := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
			"iss": tIssuer, "aud": aud, "sub": "kc-sub-1", "acr": tACR,
			"sid": "sid-1", "jti": uuid.NewString(),
			"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(60 * time.Second).Unix(),
		})
		tok.Header["typ"], tok.Header["kid"] = "console-assertion+jwt", "k1"
		s, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
}

func sessionJWT(t *testing.T, secret string) string {
	t.Helper()
	tok, _, err := auth.Mint(auth.MintConfig{Secret: []byte(secret), TTLSecond: 60}, uuid.New(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func mustBuild(t *testing.T, opts Options) *Auth {
	t.Helper()
	a, err := Build(discard(), newStore(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// call sends one request through a's middleware to a handler that
// answers 200. The CSRF header is always set.
func call(a *Auth, method, path, header, value string) int {
	h := a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set(auth.CSRFHeader, "1")
	if header != "" {
		req.Header.Set(header, value)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestBuild_Standalone(t *testing.T) {
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", tSecret)
	t.Setenv("DCIM_JWT_OLD_SECRETS", " , "+tOldSecret+" ,")
	a := mustBuild(t, Options{DefaultToolID: "lir"})
	if a.Mode != auth.ModeStandalone {
		t.Errorf("mode %q", a.Mode)
	}
	for name, tc := range map[string]struct {
		header, value string
		want          int
	}{
		"current secret":    {"Authorization", "Bearer " + sessionJWT(t, tSecret), 200},
		"old secret":        {"Authorization", "Bearer " + sessionJWT(t, tOldSecret), 200},
		"unknown secret":    {"Authorization", "Bearer " + sessionJWT(t, "some-other-secret-some-other-sec"), 401},
		"unknown API token": {"Authorization", "Bearer dcim_unknown", 401},
		"assertion only":    {auth.ConsoleAssertionHeader, "a.b.c", 401},
		"no credential":     {"", "", 401},
	} {
		if got := call(a, "GET", "/api/v1/lir/pools", tc.header, tc.value); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}

func TestBuild_ConsoleModes(t *testing.T) {
	for _, tc := range []struct {
		mode        string
		sessionCode int
	}{{"console", 401}, {"both", 200}} {
		t.Run(tc.mode, func(t *testing.T) {
			sign := consoleEnv(t, tc.mode)
			t.Setenv("DCIM_JWT_SECRET", tSecret)
			a := mustBuild(t, Options{DefaultToolID: "lir"})
			if string(a.Mode) != tc.mode {
				t.Errorf("mode %q", a.Mode)
			}
			const path = "/api/v1/lir/pools"
			if got := call(a, "GET", path, auth.ConsoleAssertionHeader, sign("lir")); got != 200 {
				t.Errorf("aud=lir: %d, want 200", got)
			}
			if got := call(a, "GET", path, auth.ConsoleAssertionHeader, sign("dcim")); got != 401 {
				t.Errorf("aud=dcim: %d, want 401", got)
			}
			if got := call(a, "GET", path, "Authorization", "Bearer "+sessionJWT(t, tSecret)); got != tc.sessionCode {
				t.Errorf("session JWT: %d, want %d", got, tc.sessionCode)
			}
		})
	}
}

func TestBuild_ToolIDOverridesDefault(t *testing.T) {
	sign := consoleEnv(t, "console")
	t.Setenv("OTTER_CONSOLE_TOOL_ID", "other")
	a := mustBuild(t, Options{DefaultToolID: "dcim"})
	if got := call(a, "GET", "/x", auth.ConsoleAssertionHeader, sign("other")); got != 200 {
		t.Errorf("configured tool id: %d, want 200", got)
	}
	if got := call(a, "GET", "/x", auth.ConsoleAssertionHeader, sign("dcim")); got != 401 {
		t.Errorf("default tool id: %d, want 401", got)
	}
}

func TestBuild_LIRTool(t *testing.T) {
	for _, tc := range []struct {
		name, env string
		allow     bool
		want      int
	}{
		{"unset", "", true, 401},
		{"blank", "  ", true, 401},
		{"set", " lir ", true, 200},
		{"set in a binary that does not allow it", "lir", false, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sign := consoleEnv(t, "console")
			t.Setenv("OTTER_CONSOLE_LIR_TOOL_ID", tc.env)
			a := mustBuild(t, Options{DefaultToolID: "dcim", AllowLIRTool: tc.allow})
			if got := call(a, "GET", "/api/v1/auth/me", auth.ConsoleAssertionHeader, sign("lir")); got != tc.want {
				t.Errorf("aud=lir: %d, want %d", got, tc.want)
			}
			if got := call(a, "GET", "/api/v1/inventory/sites", auth.ConsoleAssertionHeader, sign("lir")); got != 401 {
				t.Errorf("aud=lir on another path: %d, want 401", got)
			}
			if got := call(a, "GET", "/api/v1/inventory/sites", auth.ConsoleAssertionHeader, sign("dcim")); got != 200 {
				t.Errorf("aud=dcim: %d, want 200", got)
			}
		})
	}
}

func TestBuild_Refuses(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		opts Options
	}{
		"unknown mode":           {env: map[string]string{"OTTER_AUTH_MODE": "oidc", "DCIM_JWT_SECRET": tSecret}},
		"both without a secret":  {env: map[string]string{"OTTER_AUTH_MODE": "both", auth.EnvInsecureStub: "true"}},
		"no console issuer":      {env: map[string]string{"OTTER_CONSOLE_ISSUER": ""}},
		"no JWKS URL":            {env: map[string]string{"OTTER_CONSOLE_JWKS_URL": ""}},
		"JWKS over http":         {env: map[string]string{"OTTER_CONSOLE_JWKS_URL": "http://console.test/jwks"}},
		"no required acr":        {env: map[string]string{"OTTER_CONSOLE_REQUIRED_ACR": ""}},
		"no upstream issuer":     {opts: Options{DefaultToolID: "lir", OIDCIssuer: "https://idp.test"}},
		"no tool id":             {opts: Options{OIDCIssuer: ""}},
		"wrong upstream issuer":  {env: map[string]string{"OTTER_CONSOLE_UPSTREAM_ISSUER": "https://evil"}, opts: Options{DefaultToolID: "lir", OIDCIssuer: "https://idp.test"}},
		"LIR tool id not unique": {env: map[string]string{"OTTER_CONSOLE_LIR_TOOL_ID": "dcim"}, opts: Options{DefaultToolID: "dcim", AllowLIRTool: true}},
	} {
		t.Run(name, func(t *testing.T) {
			consoleEnv(t, "console")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if name != "no tool id" && tc.opts == (Options{}) {
				tc.opts.DefaultToolID = "dcim"
			}
			if a, err := Build(discard(), newStore(), tc.opts); err == nil || a != nil {
				t.Errorf("got %v, %v; want an error", a, err)
			}
		})
	}
}

func TestBuild_NoSecretPanicsWithoutStub(t *testing.T) {
	cleanEnv(t)
	defer func() {
		if recover() == nil {
			t.Error("no panic")
		}
	}()
	_, _ = Build(discard(), newStore(), Options{DefaultToolID: "dcim"})
}

// Walks every otter-go route, so a renamed or new route cannot change
// what an LIR assertion reaches without failing here. Keep the handler
// list in step with cmd/otter-go/main.go.
func TestLIRTool_ReachesOnlyFiveRoutes(t *testing.T) {
	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		(&auth.Handler{}).Mount(r)
		r.Route("/inventory", func(r chi.Router) {
			(&sites.Handler{}).Mount(r)
			(&regions.Handler{}).Mount(r)
			(&locations.Handler{}).Mount(r)
			(&racks.Handler{}).Mount(r)
			(&assets.Handler{}).Mount(r)
			(&cables.Handler{}).Mount(r)
		})
		(&ipam.Handler{}).Mount(r)
		(&lir.Handler{}).Mount(r)
		(&power.Handler{}).Mount(r)
		(&bgp.Handler{}).Mount(r)
		(&dns.Handler{}).Mount(r)
		(&audit.Handler{}).Mount(r)
		(&alerts.Handler{}).Mount(r)
		(&notifications.Handler{}).Mount(r)
		(&collectors.Handler{}).Mount(r)
		(&ingest.Handler{}).Mount(r)
		(&organization.Handler{}).Mount(r)
		(&nicreg.Handler{}).Mount(r)
		(&stencils.Handler{}).Mount(r)
		(&telemetry.Handler{}).Mount(r)
		(&admin.Handler{}).Mount(r)
		(&search.Handler{}).Mount(r)
		(&dashboards.Handler{}).Mount(r)
	})

	sign := consoleEnv(t, "console")
	t.Setenv("OTTER_CONSOLE_LIR_TOOL_ID", "lir")
	a := mustBuild(t, Options{DefaultToolID: "dcim", AllowLIRTool: true})

	param := regexp.MustCompile(`\{[^}]+\}`)
	var got []string
	routes := 0
	err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		routes++
		// Walk reports a subrouter's "/" route with a trailing slash;
		// clients call it without.
		route = strings.TrimSuffix(route, "/")
		path := param.ReplaceAllString(route, uuid.NewString())
		switch code := call(a, method, path, auth.ConsoleAssertionHeader, sign("lir")); code {
		case http.StatusOK:
			got = append(got, method+" "+route)
		case http.StatusUnauthorized:
		default:
			t.Errorf("%s %s: %d, want 200 or 401", method, route, code)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /api/v1/auth/me",
		"GET /api/v1/ipam/fabrics",
		"GET /api/v1/ipam/vrfs",
		"GET /api/v1/organizations",
		"POST /api/v1/ipam/supernets/{id}/move",
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("reachable routes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	t.Logf("%d routes checked", routes)
}
