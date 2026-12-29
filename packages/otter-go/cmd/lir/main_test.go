package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/admin"
	"github.com/usg-dcim/packages/otter-go/internal/alerts"
	"github.com/usg-dcim/packages/otter-go/internal/assets"
	"github.com/usg-dcim/packages/otter-go/internal/audit"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/authwire"
	"github.com/usg-dcim/packages/otter-go/internal/bgp"
	"github.com/usg-dcim/packages/otter-go/internal/cables"
	"github.com/usg-dcim/packages/otter-go/internal/clientip"
	"github.com/usg-dcim/packages/otter-go/internal/collectors"
	"github.com/usg-dcim/packages/otter-go/internal/dashboards"
	"github.com/usg-dcim/packages/otter-go/internal/dns"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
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

const testSecret = "primary-secret-primary-secret-32"

// lirRoutes is every LIR route and the capability it needs. Both
// services must serve exactly this; when otter-go drops LIR, drop it
// from the comparison and keep the list.
// unlimited marks the ones that need it without a scope limit.
var lirRoutes = []struct {
	method, path, capability string
	unlimited                bool
}{
	{"GET", "/pools", "lir:pools:read", false},
	{"POST", "/pools", "lir:pools:create", true},
	{"GET", "/pools/{id}", "lir:pools:read", false},
	{"PATCH", "/pools/{id}", "lir:pools:update", true},
	{"DELETE", "/pools/{id}", "lir:pools:delete", true},
	{"GET", "/pools/{id}/supernets", "lir:pools:read", false},
	{"POST", "/pools/{id}/supernets", "lir:pools:update", true},
	{"DELETE", "/pools/{id}/supernets/{supernet_id}", "lir:pools:update", true},
	{"GET", "/requests", "lir:requests:read", false},
	{"POST", "/requests", "lir:requests:create", false},
	{"GET", "/requests/{id}", "lir:requests:read", false},
	{"POST", "/requests/{id}/cancel", "lir:requests:cancel", false},
	{"POST", "/requests/{id}/approve", "lir:requests:approve", false},
	{"POST", "/requests/{id}/reject", "lir:requests:reject", false},
	{"GET", "/allocations", "lir:allocations:read", false},
	{"GET", "/allocations/{id}", "lir:allocations:read", false},
	{"POST", "/allocations/{id}/arin/retry", "lir:allocations:arin-retry", false},
	{"POST", "/allocations/{id}/return-request", "lir:allocations:return-request", false},
	{"POST", "/allocations/{id}/return-confirm", "lir:allocations:return-confirm", false},
}

// fakeStore signs in one active account holding caps, limited by scopes
// when set. mapped is what identity provider roles add. Methods that are
// not implemented panic through the nil embedded interface.
type fakeStore struct {
	authwire.Store
	caps   []string
	scopes []dbq.GetUserScopedCapabilitiesRow
	mapped []dbq.GetIdpRoleScopedCapabilitiesRow
}

func (f *fakeStore) GetUser(_ context.Context, id uuid.UUID) (dbq.User, error) {
	return dbq.User{ID: id, IsActive: true}, nil
}
func (f *fakeStore) IsJtiRevoked(context.Context, string) (bool, error) { return false, nil }
func (f *fakeStore) GetUserCapabilities(context.Context, uuid.UUID) ([]string, error) {
	return f.caps, nil
}
func (f *fakeStore) GetUserScopedCapabilities(context.Context, uuid.UUID) ([]dbq.GetUserScopedCapabilitiesRow, error) {
	return f.scopes, nil
}
func (f *fakeStore) GetIdpRoleScopedCapabilities(context.Context, []string) ([]dbq.GetIdpRoleScopedCapabilitiesRow, error) {
	return f.mapped, nil
}
func (f *fakeStore) GetCollectorByEnrollmentToken(context.Context, string) (dbq.GetCollectorByEnrollmentTokenRow, error) {
	return dbq.GetCollectorByEnrollmentTokenRow{ID: uuid.New(), Activated: true}, nil
}

// emptyLIR is a database with no LIR rows.
type emptyLIR struct{ lir.Querier }

func (emptyLIR) ListLirPools(context.Context, dbq.ListLirPoolsParams) ([]dbq.LirPool, error) {
	return nil, nil
}
func (emptyLIR) CountLirPools(context.Context) (int64, error) { return 0, nil }
func (emptyLIR) GetLirPool(context.Context, uuid.UUID) (dbq.LirPool, error) {
	return dbq.LirPool{}, pgx.ErrNoRows
}
func (emptyLIR) LockLirPoolForDelete(context.Context, uuid.UUID) (dbq.LockLirPoolForDeleteRow, error) {
	return dbq.LockLirPoolForDeleteRow{}, pgx.ErrNoRows
}
func (emptyLIR) GetSupernetForLirAttach(context.Context, uuid.UUID) (dbq.GetSupernetForLirAttachRow, error) {
	return dbq.GetSupernetForLirAttachRow{}, pgx.ErrNoRows
}
func (emptyLIR) ListLirRequests(context.Context, dbq.ListLirRequestsParams) ([]dbq.LirRequest, error) {
	return nil, nil
}
func (emptyLIR) CountLirRequests(context.Context, dbq.CountLirRequestsParams) (int64, error) {
	return 0, nil
}
func (emptyLIR) GetLirRequest(context.Context, uuid.UUID) (dbq.LirRequest, error) {
	return dbq.LirRequest{}, pgx.ErrNoRows
}
func (emptyLIR) ListLirAllocations(context.Context, dbq.ListLirAllocationsParams) ([]dbq.ListLirAllocationsRow, error) {
	return nil, nil
}
func (emptyLIR) CountLirAllocations(context.Context, dbq.CountLirAllocationsParams) (int64, error) {
	return 0, nil
}
func (emptyLIR) GetLirAllocation(context.Context, uuid.UUID) (dbq.GetLirAllocationRow, error) {
	return dbq.GetLirAllocationRow{}, pgx.ErrNoRows
}

// otterGoRouter repeats the router cmd/otter-go builds inline in main.
// Keep the handler list in step with it.
func otterGoRouter(authMW func(http.Handler) http.Handler, h *lir.Handler) chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(defaultClientIP)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(30 * time.Second))
	// limitedAfter in cmd/otter-go, without the larger bulk routes.
	limit := httpx.LimitBody(func(*http.Request) int64 { return httpx.MiB })
	signIn := authMW
	authMW = func(next http.Handler) http.Handler { return signIn(limit(next)) }
	r.Route("/api/v1", func(r chi.Router) {
		(&auth.Handler{}).Mount(r, authMW)
		r.Group(func(r chi.Router) {
			r.Use(authMW)
			r.Route("/inventory", func(r chi.Router) {
				(&sites.Handler{}).Mount(r)
				(&regions.Handler{}).Mount(r)
				(&locations.Handler{}).Mount(r)
				(&racks.Handler{}).Mount(r)
				(&assets.Handler{}).Mount(r)
				(&cables.Handler{}).Mount(r)
			})
			(&ipam.Handler{}).Mount(r)
			h.Mount(r)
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
	})
	return r
}

// routes lists "METHOD /path" for every route under prefix, sorted.
func routes(t *testing.T, r chi.Router, prefix string) []string {
	t.Helper()
	var out []string
	err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		// Walk reports a subrouter's "/" route with a trailing slash;
		// clients call it without.
		if route = strings.TrimSuffix(route, "/"); strings.HasPrefix(route, prefix) {
			out = append(out, method+" "+route)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func wantRoutes() []string {
	var out []string
	for _, rt := range lirRoutes {
		out = append(out, rt.method+" /api/v1/lir"+rt.path)
	}
	slices.Sort(out)
	return out
}

func cleanEnv(t *testing.T) {
	for _, k := range []string{
		"DCIM_JWT_SECRET", "DCIM_JWT_OLD_SECRETS", "DCIM_TRUSTED_PROXIES", auth.EnvInsecureStub, "OTTER_AUTH_MODE", "DCIM_OIDC_ISSUER",
		"OTTER_CONSOLE_UPSTREAM_ISSUER", "OTTER_CONSOLE_JWKS_URL", "OTTER_CONSOLE_JWKS_ALLOW_HTTP",
		"OTTER_CONSOLE_JWKS_REFRESH_SECS", "OTTER_CONSOLE_REQUIRED_ACR", "OTTER_CONSOLE_ISSUER",
		"OTTER_CONSOLE_TOOL_ID", "OTTER_CONSOLE_LEEWAY_SECS", "OTTER_CONSOLE_DEV_ACR_ALLOWED",
	} {
		t.Setenv(k, "")
	}
}

func jsonLog(w *bytes.Buffer) *slog.Logger { return slog.New(slog.NewJSONHandler(w, nil)) }

func mustAuth(t *testing.T, q authwire.Store) func(http.Handler) http.Handler {
	t.Helper()
	mw, err := buildAuth(slog.New(slog.DiscardHandler), q)
	if err != nil {
		t.Fatal(err)
	}
	return mw
}

func bearer(t *testing.T, subject uuid.UUID, idpRoles ...string) string {
	t.Helper()
	tok, _, err := auth.Mint(auth.MintConfig{Secret: []byte(testSecret), TTLSecond: 600}, subject, idpRoles, false)
	if err != nil {
		t.Fatal(err)
	}
	return "Bearer " + tok
}

func send(h http.Handler, method, path, authorization, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func alive(context.Context) error { return nil }

// defaultClientIP is the client address middleware with its default setting.
func defaultClientIP(next http.Handler) http.Handler {
	mw, err := clientip.New("")
	if err != nil {
		panic(err)
	}
	return mw(next)
}

func TestRouteSet_SameAsOtterGo(t *testing.T) {
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	mw := mustAuth(t, &fakeStore{})
	mine := newRouter(alive, defaultClientIP, mw, &lir.Handler{})
	want := wantRoutes()
	if got := routes(t, mine, "/api/"); !slices.Equal(got, want) {
		t.Errorf("lir serves:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := routes(t, otterGoRouter(mw, &lir.Handler{}), "/api/v1/lir"); !slices.Equal(got, want) {
		t.Errorf("otter-go serves:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := routes(t, mine, ""); len(got) != len(want)+2 {
		t.Errorf("unexpected routes besides /healthz and /readyz: %v", got)
	}
}

// Sends the same requests to both routers and compares the answers.
func TestResponses_SameAsOtterGo(t *testing.T) {
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	store := &fakeStore{}
	mw := mustAuth(t, store)
	h := &lir.Handler{Q: emptyLIR{}}
	mine, otter := newRouter(alive, defaultClientIP, mw, h), otterGoRouter(mw, h)
	token, mappedToken := bearer(t, uuid.New()), bearer(t, uuid.New(), "idp-role")

	var others []string // every capability, to drop one at a time
	for _, rt := range lirRoutes {
		if !slices.Contains(others, rt.capability) {
			others = append(others, rt.capability)
		}
	}
	for _, rt := range lirRoutes {
		path := "/api/v1/lir" + rt.path
		path = strings.NewReplacer("{id}", uuid.NewString(), "{supernet_id}", uuid.NewString()).Replace(path)
		without := slices.DeleteFunc(slices.Clone(others), func(c string) bool { return c == rt.capability })
		for _, tc := range []struct {
			name, authorization, body string
			caps                      []string
			want                      int // 0: anything but 401, 403 and 5xx
		}{
			{"no credential", "", "", nil, 401},
			{"bad token", "Bearer nope", "", nil, 401},
			{"collector token", "Bearer enroll_x", "", nil, 403},
			{"every other capability", token, "", without, 403},
			{"only this capability", token, "", []string{rt.capability}, 0},
			{"malformed body", token, "{", []string{rt.capability}, 0},
			{"valid body", token, `{"reason":"x"}`, []string{rt.capability}, 0},
			{"oversized body", token, strings.Repeat(" ", httpx.MiB+1), []string{rt.capability}, 413},
			{"oversized body, no credential", "", strings.Repeat(" ", httpx.MiB+1), nil, 401},
		} {
			store.caps = tc.caps
			a, b := send(mine, rt.method, path, tc.authorization, tc.body), send(otter, rt.method, path, tc.authorization, tc.body)
			if a.Code != b.Code || a.Body.String() != b.Body.String() || a.Header().Get("Content-Type") != b.Header().Get("Content-Type") {
				t.Errorf("%s %s, %s: lir %d %q, otter-go %d %q", rt.method, rt.path, tc.name, a.Code, a.Body, b.Code, b.Body)
			}
			switch {
			case tc.want != 0 && a.Code != tc.want:
				t.Errorf("%s %s, %s: %d, want %d", rt.method, rt.path, tc.name, a.Code, tc.want)
			case tc.want == 0 && (a.Code == 401 || a.Code == 403 || a.Code >= 500):
				t.Errorf("%s %s, %s: %d %s", rt.method, rt.path, tc.name, a.Code, a.Body)
			}
		}

		// Limited to one organization, through a direct or a mapped role.
		dim, org := "organization", uuid.NewString()
		for name, s := range map[string]struct {
			token string
			store fakeStore
		}{
			"direct role": {token, fakeStore{caps: []string{rt.capability},
				scopes: []dbq.GetUserScopedCapabilitiesRow{{Code: rt.capability, ScopeType: &dim, TargetID: &org}}}},
			"mapped role": {mappedToken, fakeStore{
				mapped: []dbq.GetIdpRoleScopedCapabilitiesRow{{Code: rt.capability, ScopeType: dim, TargetID: org}}}},
		} {
			*store = s.store
			a, b := send(mine, rt.method, path, s.token, `{"reason":"x"}`), send(otter, rt.method, path, s.token, `{"reason":"x"}`)
			if a.Code != b.Code || a.Body.String() != b.Body.String() {
				t.Errorf("%s %s, limited %s: lir %d %q, otter-go %d %q", rt.method, rt.path, name, a.Code, a.Body, b.Code, b.Body)
			}
			if refused := a.Code == 403; refused != rt.unlimited || a.Code == 401 || a.Code >= 500 {
				t.Errorf("%s %s, limited %s: %d %s, want 403 = %v", rt.method, rt.path, name, a.Code, a.Body, rt.unlimited)
			}
		}
		*store = fakeStore{}
	}

	store.caps = []string{"*"}
	for _, rt := range []struct{ method, path string }{
		{"GET", "/api/v1/lir"}, {"GET", "/api/v1/lir/nope"}, {"PUT", "/api/v1/lir/pools"},
		{"GET", "/api/v1/lir/pools/"}, {"GET", "/api/v1/lir/pools/not-a-uuid"}, {"GET", "/api/v1/lir/pools?limit=9999&offset=-1"},
	} {
		a, b := send(mine, rt.method, rt.path, token, ""), send(otter, rt.method, rt.path, token, "")
		if a.Code != b.Code || a.Body.String() != b.Body.String() {
			t.Errorf("%s %s: lir %d %q, otter-go %d %q", rt.method, rt.path, a.Code, a.Body, b.Code, b.Body)
		}
	}
}

func TestHealth(t *testing.T) {
	deny := func(http.Handler) http.Handler { return http.NotFoundHandler() }
	pingErr := error(nil)
	r := newRouter(func(context.Context) error { return pingErr }, defaultClientIP, deny, &lir.Handler{})
	for _, tc := range []struct {
		path string
		err  error
		code int
		body string
	}{
		{"/healthz", nil, 200, `{"status":"ok"}`},
		{"/healthz", errors.New("down"), 200, `{"status":"ok"}`},
		{"/readyz", nil, 200, `{"status":"ready"}`},
		{"/readyz", errors.New("down"), 503, `{"detail":"db unavailable"}`},
	} {
		pingErr = tc.err
		if rec := send(r, "GET", tc.path, "", ""); rec.Code != tc.code || strings.TrimSpace(rec.Body.String()) != tc.body {
			t.Errorf("%s with %v: %d %s", tc.path, tc.err, rec.Code, rec.Body)
		}
	}
}

func TestBuildAuth_Issuer(t *testing.T) {
	const idp = "https://idp.test/realms/x"
	for name, tc := range map[string]struct {
		mode, issuer, upstream string
		warn, fail             bool
	}{
		"standalone":                    {mode: "standalone"},
		"console, no issuer":            {mode: "console", warn: true},
		"both, no issuer":               {mode: "both", warn: true},
		"console, blank issuer":         {mode: "console", issuer: " ", warn: true},
		"console, same issuer":          {mode: "console", issuer: idp, upstream: idp + "/"},
		"console, different issuer":     {mode: "console", issuer: idp, upstream: "https://other.test", fail: true},
		"console, upstream not set":     {mode: "console", issuer: idp, fail: true},
		"console, issuer only upstream": {mode: "console", upstream: idp, warn: true},
	} {
		t.Run(name, func(t *testing.T) {
			cleanEnv(t)
			t.Setenv("DCIM_JWT_SECRET", testSecret)
			t.Setenv("OTTER_AUTH_MODE", tc.mode)
			t.Setenv("DCIM_OIDC_ISSUER", tc.issuer)
			t.Setenv("OTTER_CONSOLE_UPSTREAM_ISSUER", tc.upstream)
			t.Setenv("OTTER_CONSOLE_ISSUER", "https://console.test")
			t.Setenv("OTTER_CONSOLE_JWKS_URL", "https://console.test/jwks")
			t.Setenv("OTTER_CONSOLE_REQUIRED_ACR", "urn:test:cac")
			var logs bytes.Buffer
			_, err := buildAuth(jsonLog(&logs), &fakeStore{})
			if (err != nil) != tc.fail {
				t.Errorf("err = %v, want failure %v", err, tc.fail)
			}
			if got := strings.Contains(logs.String(), `"level":"WARN","msg":"console_issuer_unchecked"`); got != tc.warn {
				t.Errorf("warned = %v, want %v; logs:\n%s", got, tc.warn, &logs)
			}
		})
	}
}
