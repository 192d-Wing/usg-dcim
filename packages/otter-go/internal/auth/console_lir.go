// The LIR web app is its own console tool, so its assertions name the
// LIR tool as audience. It still needs a few otter-go endpoints; this
// file lists them. An LIR assertion is refused everywhere else.
package auth

import (
	"net/http"
	"strings"

	"github.com/google/uuid"
)

const (
	lirMovePrefix = "/api/v1/ipam/supernets/"
	lirMoveSuffix = "/move"
)

// lirMayCall reports whether an assertion for ConsoleConfig.LIRAudience
// is accepted on r. Paths must match exactly. Nothing is cleaned or
// decoded first, so "..", doubled or trailing slashes and escaped
// characters never match.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-3 (Access Enforcement) — LIR assertions are denied unless method and path are listed
// - NIST 800-53: AC-6 (Least Privilege) — the LIR tool cannot use the rest of the DCIM API
func lirMayCall(r *http.Request) bool {
	// The router matches on RawPath when it is set, so refuse escaped paths.
	if r.URL.RawPath != "" {
		return false
	}
	switch r.Method {
	case http.MethodGet:
		switch r.URL.Path {
		case "/api/v1/auth/me",
			"/api/v1/organizations",
			"/api/v1/ipam/fabrics",
			"/api/v1/ipam/vrfs":
			return true
		}
	case http.MethodPost:
		id, ok := strings.CutPrefix(r.URL.Path, lirMovePrefix)
		if !ok {
			return false
		}
		id, ok = strings.CutSuffix(id, lirMoveSuffix)
		return ok && isCanonicalUUID(id)
	}
	return false
}

// isCanonicalUUID accepts only the 36-character form; uuid.Parse alone
// also takes braces, a urn: prefix and undashed hex.
func isCanonicalUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	_, err := uuid.Parse(s)
	return err == nil
}
