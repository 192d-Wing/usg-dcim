package auth

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/usg-dcim/packages/otter-go/internal/httpx"
)

const (
	apiTokenPrefix       = "dcim_"
	collectorTokenPrefix = "enroll_"

	capCollectorIngest = "collectors:ingest:write"
)

// CollectorIdentity is set on a Principal that signed in with a
// collector's enrollment token.
type CollectorIdentity struct {
	ID     uuid.UUID
	SiteID uuid.UUID
}

// isMachineToken reports whether raw is a token looked up in the database
// rather than a session JWT.
func isMachineToken(raw string) bool {
	return strings.HasPrefix(raw, apiTokenPrefix) || strings.HasPrefix(raw, collectorTokenPrefix)
}

// serveMachineToken authenticates an API or enrollment token and calls next.
func serveMachineToken(q Querier, raw string, next http.Handler, w http.ResponseWriter, r *http.Request) {
	var p Principal
	var ok bool
	if strings.HasPrefix(raw, collectorTokenPrefix) {
		if p, ok = collectorPrincipal(r.Context(), q, raw); !ok {
			httpx.Error(w, http.StatusUnauthorized, "invalid collector token")
			return
		}
		if !collectorMayCall(p.Collector, r) {
			httpx.Error(w, http.StatusForbidden, "collector tokens can only send this collector's heartbeat and telemetry")
			return
		}
	} else if p, ok = apiTokenPrincipal(r.Context(), q, raw); !ok {
		httpx.Error(w, http.StatusUnauthorized, "invalid api token")
		return
	}
	ctx := WithScopeFilterCache(context.WithValue(r.Context(), principalKey, p))
	next.ServeHTTP(w, r.WithContext(ctx))
}

// collectorPrincipal resolves an enroll_ token to its collector. The first
// use makes the token permanent; see GetCollectorByEnrollmentToken.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: IA-3 (Device Identification and Authentication) — each collector signs in as itself
// - NIST 800-53: IA-5(1) (Authenticator Management) — unused enrollment tokens expire after an hour
func collectorPrincipal(ctx context.Context, q Querier, raw string) (Principal, bool) {
	c, err := q.GetCollectorByEnrollmentToken(ctx, hashAPIToken(raw))
	if err != nil {
		return Principal{}, false
	}
	if !c.Activated {
		if err := q.ActivateCollectorToken(ctx, c.ID); err != nil {
			return Principal{}, false
		}
	}
	return Principal{
		Capabilities: []string{capCollectorIngest},
		Label:        "collector:" + c.ID.String(),
		Method:       MethodCollector,
		Collector:    &CollectorIdentity{ID: c.ID, SiteID: c.SiteID},
	}, true
}

// collectorMayCall is an allowlist because many read routes only require
// that the caller is signed in.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-6 (Least Privilege) — collector tokens reach only their own two endpoints
func collectorMayCall(c *CollectorIdentity, r *http.Request) bool {
	// The router matches on RawPath when it is set, so refuse escaped paths.
	if r.Method != http.MethodPost || r.URL.RawPath != "" {
		return false
	}
	switch r.URL.Path {
	case "/api/v1/ingest/telemetry", "/api/v1/collectors/" + c.ID.String() + "/heartbeat":
		return true
	}
	return false
}
