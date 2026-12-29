package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/usg-dcim/packages/otter-go/internal/assets"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/dns"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
	"github.com/usg-dcim/packages/otter-go/internal/ingest"
	"github.com/usg-dcim/packages/otter-go/internal/ipam"
)

// Every entry must be a route that exists, or the endpoint would quietly
// fall back to the small limit.
func TestBulkRoutesExist(t *testing.T) {
	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		r.Route("/inventory", func(r chi.Router) { (&assets.Handler{}).Mount(r) })
		(&ipam.Handler{}).Mount(r)
		(&dns.Handler{}).Mount(r)
		(&ingest.Handler{}).Mount(r)
	})
	served := map[string]bool{}
	err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		served[method+" "+strings.ReplaceAll(route, "{id}", "*")] = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bulkRoutes {
		if !served[b.method+" "+b.path] {
			t.Errorf("no route %s %s", b.method, b.path)
		}
	}
}

func TestBodyLimit(t *testing.T) {
	const small, bulk = httpx.MiB, 16 * httpx.MiB
	id := uuid.NewString()
	signedIn := func(next http.Handler) http.Handler { // stands in for authwire
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "" {
				httpx.Error(w, http.StatusUnauthorized, "missing bearer token")
				return
			}
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Capabilities: []string{"*"}})))
		})
	}
	read := 0
	h := limitedAfter(signedIn)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		read = len(b)
	}))
	post := func(method, path, authorization string, size int, chunked bool) *httptest.ResponseRecorder {
		var body io.Reader = strings.NewReader(strings.Repeat("a", size))
		if chunked {
			body = struct{ io.Reader }{body}
		}
		req := httptest.NewRequest(method, path, body)
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for _, tc := range []struct {
		method, path string
		limit        int
	}{
		{"POST", "/api/v1/ingest/telemetry", bulk},
		{"POST", "/api/v1/inventory/assets/bulk", bulk},
		{"POST", "/api/v1/ipam/subnets/bulk", bulk},
		{"POST", "/api/v1/ipam/addresses/bulk", bulk},
		{"POST", "/api/v1/ipam/dhcp/servers/" + id + "/scopes", bulk},
		{"PATCH", "/api/v1/ipam/dhcp/scopes/" + id, bulk},
		{"POST", "/api/v1/dns/zones/" + id + "/import", bulk},
		{"POST", "/api/v1/dns/blocklists/" + id + "/entries/bulk", bulk},

		{"PUT", "/api/v1/ingest/telemetry", small},
		{"POST", "/api/v1/ingest/telemetry/", small},
		{"POST", "/api/v1/ingest/Telemetry", small},
		{"POST", "/api/v1/ingest%2Ftelemetry", small},
		{"POST", "/api/v1/dns/zones/" + id + "/x/import", small},
		{"POST", "/api/v1/dns/zones/" + id, small},
		{"POST", "/api/v1/ipam/dhcp/scopes/" + id + "/push", small},
		{"PATCH", "/api/v1/ipam/dhcp/servers/" + id, small},
		{"POST", "/api/v1/organizations", small},
		{"POST", "/api/v1/auth/tokens", small},
	} {
		tooLarge := `{"detail":"request body is larger than 1 MiB"}`
		if tc.limit == bulk {
			tooLarge = `{"detail":"request body is larger than 16 MiB"}`
		}
		for _, chunked := range []bool{false, true} {
			read = -1
			if rec := post(tc.method, tc.path, "Bearer x", tc.limit, chunked); rec.Code != 200 || read != tc.limit {
				t.Errorf("%s %s, at the limit, chunked %v: %d, read %d", tc.method, tc.path, chunked, rec.Code, read)
			}
			rec := post(tc.method, tc.path, "Bearer x", tc.limit+1, chunked)
			if rec.Code != 413 || strings.TrimSpace(rec.Body.String()) != tooLarge {
				t.Errorf("%s %s, one byte over, chunked %v: %d %s", tc.method, tc.path, chunked, rec.Code, rec.Body)
			}
			if rec := post(tc.method, tc.path, "", tc.limit+1, chunked); rec.Code != 401 {
				t.Errorf("%s %s, over and not signed in: %d, want 401", tc.method, tc.path, rec.Code)
			}
		}
	}
}
