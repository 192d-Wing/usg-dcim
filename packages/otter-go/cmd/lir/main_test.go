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

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/authwire"
	"github.com/usg-dcim/packages/otter-go/internal/clientip"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
	"github.com/usg-dcim/packages/otter-go/internal/lir"
)

const testSecret = "primary-secret-primary-secret-32"

// lirRoutes is every LIR route and the capability it needs. lir must
// serve exactly this, and otter-go none of it.
// unlimited marks the ones that need it without a scope limit.
var lirRoutes = []lirRoute{
	{"GET", "/pools", "lir:pools:read", false},
	{"POST", "/pools", "lir:pools:create", true},
	{"GET", "/pools/{id}", "lir:pools:read", false},
	{"PATCH", "/pools/{id}", "lir:pools:update", true},
	{"DELETE", "/pools/{id}", "lir:pools:delete", true},
	{"GET", "/pools/{id}/supernets", "lir:pools:read", false},
	{"GET", "/pools/{id}/available-supernets", "lir:pools:update", true}, // and ipam:supernets:read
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

type lirRoute struct {
	method, path, capability string
	unlimited                bool
}

// caps is what a caller of the route must hold.
func (rt lirRoute) caps() []string {
	if rt.path == "/pools/{id}/available-supernets" {
		return []string{rt.capability, "ipam:supernets:read"}
	}
	return []string{rt.capability}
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

func TestRouteSet(t *testing.T) {
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	r := newRouter(alive, defaultClientIP, mustAuth(t, &fakeStore{}), &lir.Handler{})
	want := append(wantRoutes(), "GET /healthz", "GET /readyz")
	slices.Sort(want)
	if got := routes(t, r, ""); !slices.Equal(got, want) {
		t.Errorf("lir serves:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// answer is a status and the exact body, without the final newline.
type answer struct {
	code int
	body string
}

// detail is an error answer.
func detail(code int, msg string) answer { return answer{code, `{"detail":"` + msg + `"}`} }

func check(t *testing.T, name string, rec *httptest.ResponseRecorder, want answer, contentType string) {
	t.Helper()
	got := answer{rec.Code, strings.TrimSuffix(rec.Body.String(), "\n")}
	if ct := rec.Header().Get("Content-Type"); got != want || ct != contentType {
		t.Errorf("%s: %d %q %s, want %d %q %s", name, got.code, ct, got.body, want.code, contentType, want.body)
	}
}

// Pins what every route answers, on a database without LIR rows. The
// values are those otter-go gave while it still served these routes.
func TestResponses(t *testing.T) {
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	store := &fakeStore{}
	r := newRouter(alive, defaultClientIP, mustAuth(t, store), &lir.Handler{Q: emptyLIR{}})
	token, mappedToken := bearer(t, uuid.New()), bearer(t, uuid.New(), "idp-role")

	const json = "application/json"
	var (
		emptyList    = answer{200, `{"items":[],"total":0,"limit":50,"offset":0}`}
		badBody      = detail(400, "bad request body")
		noPool       = detail(404, "lir pool not found")
		noSupernet   = detail(404, "supernet not found")
		noRequest    = detail(404, "lir request not found")
		noAllocation = detail(404, "lir allocation not found")
		noCredential = detail(401, "missing bearer token")
		badToken     = detail(401, "invalid bearer token")
		collector    = detail(403, "collector tokens can only send this collector's heartbeat and telemetry")
		tooLarge     = detail(413, "request body is larger than 1 MiB")
	)
	// With the capability: no body, a malformed one, and {"reason":"x"}.
	answers := map[string][3]answer{
		"GET /pools":                                 {emptyList, emptyList, emptyList},
		"POST /pools":                                {badBody, badBody, detail(422, "name and slug are required")},
		"GET /pools/{id}":                            {noPool, noPool, noPool},
		"PATCH /pools/{id}":                          {badBody, badBody, noPool},
		"DELETE /pools/{id}":                         {noPool, noPool, noPool},
		"GET /pools/{id}/supernets":                  {noPool, noPool, noPool},
		"GET /pools/{id}/available-supernets":        {noPool, noPool, noPool},
		"POST /pools/{id}/supernets":                 {noPool, noPool, noPool},
		"DELETE /pools/{id}/supernets/{supernet_id}": {noSupernet, noSupernet, noSupernet},
		"GET /requests":                              {emptyList, emptyList, emptyList},
		"POST /requests":                             {badBody, badBody, detail(422, "justification is required")},
		"GET /requests/{id}":                         {noRequest, noRequest, noRequest},
		"POST /requests/{id}/cancel":                 {noRequest, noRequest, noRequest},
		"POST /requests/{id}/approve":                {noRequest, badBody, noRequest},
		"POST /requests/{id}/reject":                 {badBody, badBody, noRequest},
		"GET /allocations":                           {emptyList, emptyList, emptyList},
		"GET /allocations/{id}":                      {noAllocation, noAllocation, noAllocation},
		"POST /allocations/{id}/arin/retry":          {noAllocation, noAllocation, noAllocation},
		"POST /allocations/{id}/return-request":      {badBody, badBody, noAllocation},
		"POST /allocations/{id}/return-confirm":      {noAllocation, badBody, noAllocation},
	}

	var others []string // every capability, to drop one at a time
	for _, rt := range lirRoutes {
		if !slices.Contains(others, rt.capability) {
			others = append(others, rt.capability)
		}
	}
	for _, rt := range lirRoutes {
		route := rt.method + " " + rt.path
		allowed, ok := answers[route]
		if !ok {
			t.Errorf("no answers listed for %s", route)
			continue
		}
		path := "/api/v1/lir" + strings.NewReplacer("{id}", uuid.NewString(), "{supernet_id}", uuid.NewString()).Replace(rt.path)
		without := slices.DeleteFunc(slices.Clone(others), func(c string) bool { return c == rt.capability })
		missing := answer{403, `{"detail":{"error":{"code":"missing_capability","message":"` + rt.capability + `"}}}`}
		for _, tc := range []struct {
			name, authorization, body string
			caps                      []string
			want                      answer
		}{
			{"no credential", "", "", nil, noCredential},
			{"bad token", "Bearer nope", "", nil, badToken},
			{"collector token", "Bearer enroll_x", "", nil, collector},
			{"every other capability", token, "", without, missing},
			{"only what it needs", token, "", rt.caps(), allowed[0]},
			{"malformed body", token, "{", rt.caps(), allowed[1]},
			{"valid body", token, `{"reason":"x"}`, rt.caps(), allowed[2]},
			{"oversized body", token, strings.Repeat(" ", httpx.MiB+1), rt.caps(), tooLarge},
			{"oversized body, no credential", "", strings.Repeat(" ", httpx.MiB+1), nil, noCredential},
		} {
			store.caps = tc.caps
			check(t, route+", "+tc.name, send(r, rt.method, path, tc.authorization, tc.body), tc.want, json)
		}

		// Limited to one organization, through a direct or a mapped role.
		limited := allowed[2]
		if rt.unlimited {
			limited = detail(403, rt.capability+" is limited by scope; this change needs it without a limit")
		}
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
			check(t, route+", limited "+name, send(r, rt.method, path, s.token, `{"reason":"x"}`), limited, json)
		}
		*store = fakeStore{}
	}

	store.caps = []string{"*"}
	noRoute := answer{404, "404 page not found"}
	for _, tc := range []struct {
		method, path string
		want         answer
		contentType  string
	}{
		{"GET", "/api/v1/lir", noRoute, "text/plain; charset=utf-8"},
		{"GET", "/api/v1/lir/nope", noRoute, "text/plain; charset=utf-8"},
		{"PUT", "/api/v1/lir/pools", answer{405, ""}, ""},
		{"GET", "/api/v1/lir/pools/", emptyList, json},
		{"GET", "/api/v1/lir/pools/not-a-uuid", detail(400, "id is not a uuid"), json},
		{"GET", "/api/v1/lir/pools?limit=9999&offset=-1", answer{200, `{"items":[],"total":0,"limit":500,"offset":0}`}, json},
	} {
		check(t, tc.method+" "+tc.path, send(r, tc.method, tc.path, token, ""), tc.want, tc.contentType)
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
