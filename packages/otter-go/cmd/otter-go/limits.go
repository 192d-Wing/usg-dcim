package main

import (
	"net/http"
	"path"

	"github.com/usg-dcim/packages/otter-go/internal/httpx"
)

const (
	maxBody     = httpx.MiB // as in cmd/lir
	maxBulkBody = 16 * httpx.MiB
)

// bulkRoutes take lists or files. "*" stands for one path segment.
var bulkRoutes = []struct{ method, path string }{
	{"POST", "/api/v1/ingest/telemetry"},
	{"POST", "/api/v1/inventory/assets/bulk"},
	{"POST", "/api/v1/ipam/subnets/bulk"},
	{"POST", "/api/v1/ipam/addresses/bulk"},
	{"POST", "/api/v1/ipam/dhcp/servers/*/scopes"}, // with all reservations
	{"PATCH", "/api/v1/ipam/dhcp/scopes/*"},
	{"POST", "/api/v1/dns/zones/*/import"},
	{"POST", "/api/v1/dns/blocklists/*/entries/bulk"},
}

// bodyLimit returns the body size allowed for r. A path that is not
// exactly in bulkRoutes gets the small limit.
func bodyLimit(r *http.Request) int64 {
	p := r.URL.RawPath // what chi routes on, when set
	if p == "" {
		p = r.URL.Path
	}
	for _, b := range bulkRoutes {
		if ok, _ := path.Match(b.path, p); ok && r.Method == b.method {
			return maxBulkBody
		}
	}
	return maxBody
}

// limitedAfter adds the body limit behind authMW, so a body is only read
// for a signed-in caller.
func limitedAfter(authMW func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	limit := httpx.LimitBody(bodyLimit)
	return func(next http.Handler) http.Handler { return authMW(limit(next)) }
}
