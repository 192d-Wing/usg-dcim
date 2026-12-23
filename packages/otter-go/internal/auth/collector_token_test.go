package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
)

func TestCollectorToken(t *testing.T) {
	const token = "enroll_abc"
	id, site := uuid.New(), uuid.New()
	heartbeat := "/api/v1/collectors/" + id.String() + "/heartbeat"
	cases := []struct {
		name, method, path, token string
		want                      int
	}{
		{"own heartbeat", "POST", heartbeat, token, 200},
		{"telemetry", "POST", "/api/v1/ingest/telemetry", token, 200},
		{"other heartbeat", "POST", "/api/v1/collectors/" + uuid.NewString() + "/heartbeat", token, 403},
		{"wrong method", "GET", heartbeat, token, 403},
		{"read-only route", "GET", "/api/v1/collectors", token, 403},
		{"token management", "POST", "/api/v1/auth/tokens", token, 403},
		{"dns bundle", "GET", "/api/v1/dns/servers/" + uuid.NewString() + "/bundle", token, 403},
		{"dot segments", "POST", "/api/v1/ingest/telemetry/../../collectors/enroll", token, 403},
		{"escaped path", "POST", "/api/v1/ingest%2Ftelemetry", token, 403},
		{"unknown token", "POST", heartbeat, "enroll_nope", 401},
	}
	middlewares := map[string]func(q Querier) func(http.Handler) http.Handler{
		"standalone": func(q Querier) func(http.Handler) http.Handler {
			return Verifying(nopLogger(), q, VerifierConfig{PrimarySecret: []byte("s")})
		},
		"console": func(q Querier) func(http.Handler) http.Handler {
			return Dispatch(ModeConsole, nil, APITokenOnly(q))
		},
	}
	for mode, mw := range middlewares {
		for _, tc := range cases {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				q := &fakeQ{
					collector:    &dbq.GetCollectorByEnrollmentTokenRow{ID: id, SiteID: site, Activated: true},
					collectorFor: hashAPIToken(token),
				}
				var got *Principal
				h := mw(q)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					p, _ := From(r.Context())
					got = &p
				}))
				req := httptest.NewRequest(tc.method, tc.path, nil)
				req.Header.Set("Authorization", "Bearer "+tc.token)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != tc.want || (got != nil) != (tc.want == 200) {
					t.Fatalf("got %d (handler reached: %v), want %d", rec.Code, got != nil, tc.want)
				}
				if got != nil {
					checkCollectorPrincipal(t, *got, id, site)
				}
			})
		}
	}
}

func checkCollectorPrincipal(t *testing.T, p Principal, id, site uuid.UUID) {
	t.Helper()
	if p.Collector == nil || p.Collector.ID != id || p.Collector.SiteID != site {
		t.Errorf("wrong collector: %+v", p.Collector)
	}
	if len(p.Capabilities) != 1 || p.Capabilities[0] != capCollectorIngest {
		t.Errorf("capabilities %v", p.Capabilities)
	}
}

func TestCollectorToken_Activation(t *testing.T) {
	const token = "enroll_abc"
	for _, tc := range []struct {
		name      string
		activated bool
		err       error
		want      int
		writes    int
	}{
		{"first use activates", false, nil, 200, 1},
		{"later use does not write", true, nil, 200, 0},
		{"failed activation rejects", false, errors.New("db down"), 401, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &fakeQ{
				collector:    &dbq.GetCollectorByEnrollmentTokenRow{ID: uuid.New(), Activated: tc.activated},
				collectorFor: hashAPIToken(token), activateErr: tc.err,
			}
			h := APITokenOnly(q)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
			req := httptest.NewRequest("POST", "/api/v1/ingest/telemetry", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want || len(q.activated) != tc.writes {
				t.Errorf("got %d with %d writes, want %d with %d", rec.Code, len(q.activated), tc.want, tc.writes)
			}
		})
	}
}
