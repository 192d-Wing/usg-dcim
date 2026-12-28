package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const tMovePath = "/api/v1/ipam/supernets/3f2b8c1e-7a4d-4e8b-9c55-0d1e2f3a4b5c/move"

// tLIRCalls are the only calls an LIR assertion may make.
var tLIRCalls = []struct{ method, path string }{
	{"GET", "/api/v1/auth/me"},
	{"GET", "/api/v1/organizations"},
	{"GET", "/api/v1/ipam/fabrics"},
	{"GET", "/api/v1/ipam/vrfs"},
	{"POST", tMovePath},
}

// newLIRDispatchEnv is newDispatchEnv with the LIR audience set.
func newLIRDispatchEnv(t *testing.T, mode AuthMode, lirAudience string) *dispatchEnv {
	t.Helper()
	e := newDispatchEnv(t, mode)
	cfg := e.ca.Verifier.cfg
	cfg.LIRAudience = lirAudience
	v, err := NewConsoleVerifier(cfg)
	if err != nil {
		t.Fatal(err)
	}
	e.ca.Verifier = v
	return e
}

// send signs a fresh assertion for aud and sends it, with the CSRF header.
func (e *dispatchEnv) send(t *testing.T, method, target string, aud any) *httptest.ResponseRecorder {
	t.Helper()
	c := baseClaims()
	c["aud"] = aud
	req := httptest.NewRequest(method, target, nil)
	req.Header.Set(ConsoleAssertionHeader, sign(t, e.k, c, nil))
	req.Header.Set(CSRFHeader, "1")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func TestLIRAudience_AcceptedOnlyOnListedCalls(t *testing.T) {
	for _, mode := range []AuthMode{ModeConsole, ModeBoth} {
		e := newLIRDispatchEnv(t, mode, "lir")
		for _, c := range tLIRCalls {
			if got := e.send(t, c.method, c.path, "lir").Code; got != 200 {
				t.Errorf("%s: %s %s: %d, want 200", mode, c.method, c.path, got)
			}
			if got := e.send(t, c.method, c.path+"?page_size=500", "lir").Code; got != 200 {
				t.Errorf("%s: %s %s with query: %d, want 200", mode, c.method, c.path, got)
			}
			// Every other method on a listed path is refused.
			for _, m := range []string{"GET", "HEAD", "OPTIONS", "POST", "PUT", "PATCH", "DELETE", "get", "post"} {
				if m == c.method {
					continue
				}
				if got := e.send(t, m, c.path, "lir").Code; got != 401 {
					t.Errorf("%s: %s %s: %d, want 401", mode, m, c.path, got)
				}
			}
		}
	}
}

func TestLIRAudience_RefusedElsewhere(t *testing.T) {
	const id = "3f2b8c1e-7a4d-4e8b-9c55-0d1e2f3a4b5c"
	const sn = "/api/v1/ipam/supernets/"
	cases := []struct{ method, target string }{
		{"GET", "/"},
		{"GET", "/api/v1/auth/tokens"},
		{"POST", "/api/v1/auth/tokens"},
		{"GET", "/api/v1/lir/pools"},
		{"GET", "/api/v1/inventory/sites"},
		{"GET", "/api/v1/organizations/" + id},
		{"GET", "/api/v1/ipam/fabrics/" + id},
		{"GET", "/api/v1/ipam/supernets"},
		{"PATCH", sn + id},
		// Slashes and case.
		{"GET", "/api/v1/auth/me/"},
		{"GET", "/api/v1/organizations/"},
		{"GET", "/api/v1//organizations"},
		{"GET", "//api/v1/organizations"},
		{"GET", "/api/v1/Organizations"},
		{"GET", "/prefix/api/v1/organizations"},
		{"POST", sn + id + "/move/"},
		{"POST", sn + "/" + id + "/move"},
		// Dot segments.
		{"GET", "/api/v1/./organizations"},
		{"GET", "/api/v1/ipam/../organizations"},
		{"GET", "/api/v1/organizations/.."},
		{"GET", "/api/v1/auth/me/../tokens"},
		{"POST", sn + "../supernets/" + id + "/move"},
		{"POST", sn + id + "/x/../move"},
		// Encoded characters.
		{"GET", "/api/v1/%6Frganizations"},
		{"GET", "/api/v1%2Forganizations"},
		{"GET", "/api/v1/auth%2Fme"},
		{"GET", "/api/v1/ipam/%2e%2e/organizations"},
		{"GET", "/api/v1/organizations%2F"},
		{"GET", "/api/v1/organizations%00"},
		{"GET", "/api/v1/organizations%20"},
		{"GET", "/api/v1/organizations%3Fx"},
		{"GET", "/api/v1/organizations;x=1"},
		{"POST", sn + "%33" + id[1:] + "/move"},
		{"POST", sn + id + "%2Fmove"},
		{"POST", sn + id + "/%6Dove"},
		// Only a 36-character UUID in the move path.
		{"POST", sn + "move"},
		{"POST", sn + "/move"},
		{"POST", sn + "not-a-uuid/move"},
		{"POST", sn + strings.ReplaceAll(id, "-", "") + "/move"},
		{"POST", sn + "urn:uuid:" + id + "/move"},
		{"POST", sn + "%7B" + id + "%7D/move"},
		{"POST", sn + id[:35] + "g/move"},
		{"POST", sn + id + "/" + id + "/move"},
	}
	e := newLIRDispatchEnv(t, ModeConsole, "lir")
	for _, c := range cases {
		if got := e.send(t, c.method, c.target, "lir").Code; got != 401 {
			t.Errorf("%s %s: %d, want 401", c.method, c.target, got)
		}
		// The main audience is not limited by the list.
		if got := e.send(t, c.method, c.target, "dcim").Code; got != 200 {
			t.Errorf("%s %s with aud=dcim: %d, want 200", c.method, c.target, got)
		}
	}
	if e.q.creates != 1 {
		t.Errorf("accounts created: %d, want 1 (by aud=dcim only)", e.q.creates)
	}
}

// The router prefers RawPath, so a listed Path must not hide another route.
func TestLIRMayCall_RawPath(t *testing.T) {
	r := &http.Request{Method: "GET", URL: &url.URL{Path: "/api/v1/organizations", RawPath: "/api/v1/admin/users"}}
	if lirMayCall(r) {
		t.Error("accepted a request whose RawPath differs")
	}
}

func TestLIRAudience_UnsetRefusesEverywhere(t *testing.T) {
	e := newDispatchEnv(t, ModeConsole)
	for _, c := range tLIRCalls {
		for _, aud := range []any{"lir", "", []string{}} {
			if got := e.send(t, c.method, c.path, aud).Code; got != 401 {
				t.Errorf("%s %s aud=%v: %d, want 401", c.method, c.path, aud, got)
			}
		}
		if got := e.send(t, c.method, c.path, "dcim").Code; got != 200 {
			t.Errorf("%s %s aud=dcim: %d, want 200", c.method, c.path, got)
		}
	}
}

func TestLIRAudience_SingleAudienceRequired(t *testing.T) {
	e := newLIRDispatchEnv(t, ModeConsole, "lir")
	for _, aud := range []any{
		[]string{"dcim", "lir"}, []string{"lir", "dcim"}, []string{"lir", "lir"},
		[]string{"lir", "other"}, "other", "LIR", "", []string{},
	} {
		if got := e.send(t, "GET", "/api/v1/auth/me", aud).Code; got != 401 {
			t.Errorf("aud=%v: %d, want 401", aud, got)
		}
	}
}

// A refused LIR assertion looks the same to the client as a wrong
// audience; only the audit reason differs.
func TestLIRAudience_RefusalMatchesWrongAudience(t *testing.T) {
	e := newLIRDispatchEnv(t, ModeConsole, "lir")
	sink := &auditSink{}
	e.ca.Audit = sink
	lir := e.send(t, "GET", "/api/v1/inventory/sites", "lir")
	other := e.send(t, "GET", "/api/v1/inventory/sites", "other")
	if lir.Code != 401 || lir.Code != other.Code || lir.Body.String() != other.Body.String() {
		t.Errorf("lir: %d %s; other: %d %s", lir.Code, lir.Body, other.Code, other.Body)
	}
	rows := sink.byAction("auth.console_reject")
	if len(rows) != 2 {
		t.Fatalf("audit rows: %d, want 2", len(rows))
	}
	if got := meta(t, rows[0])["reason"]; got != errAssertionAudience.Error() {
		t.Errorf("reason %v", got)
	}
}

func TestLIRAudience_KeepsOtherChecks(t *testing.T) {
	e := newLIRDispatchEnv(t, ModeConsole, "lir")
	do := func(method, path string, hdr map[string]string, mod func(jwt.MapClaims)) int {
		c := baseClaims()
		c["aud"] = "lir"
		if mod != nil {
			mod(c)
		}
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set(ConsoleAssertionHeader, sign(t, e.k, c, nil))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		return rec.Code
	}
	if got := do("POST", tMovePath, nil, nil); got != 403 {
		t.Errorf("move without CSRF header: %d, want 403", got)
	}
	if got := do("GET", "/api/v1/auth/me", map[string]string{"Authorization": "Bearer dcim_x"}, nil); got != 401 {
		t.Errorf("with a bearer: %d, want 401", got)
	}
	for name, mod := range map[string]func(jwt.MapClaims){
		"wrong issuer": func(c jwt.MapClaims) { c["iss"] = "https://evil" },
		"wrong acr":    func(c jwt.MapClaims) { c["acr"] = "urn:test:password" },
		"expired":      func(c jwt.MapClaims) { c["exp"] = tNow.Add(-time.Minute).Unix() },
	} {
		if got := do("GET", "/api/v1/auth/me", nil, mod); got != 401 {
			t.Errorf("%s: %d, want 401", name, got)
		}
	}
	fixed := func(c jwt.MapClaims) { c["jti"] = "same" }
	if got := do("GET", "/api/v1/auth/me", nil, fixed); got != 200 {
		t.Fatalf("first use: %d", got)
	}
	if got := do("GET", "/api/v1/auth/me", nil, fixed); got != 401 {
		t.Errorf("replay: %d, want 401", got)
	}
}

// Verify has no request to check, so it never accepts the LIR audience.
func TestConsoleVerify_RefusesLIRAudience(t *testing.T) {
	e := newLIRDispatchEnv(t, ModeConsole, "lir")
	c := baseClaims()
	c["aud"] = "lir"
	if _, err := e.ca.Verifier.Verify(context.Background(), sign(t, e.k, c, nil)); err != errAssertionAudience {
		t.Errorf("got %v, want %v", err, errAssertionAudience)
	}
}

func TestNewConsoleVerifier_LIRAudienceMustDiffer(t *testing.T) {
	e := newDispatchEnv(t, ModeConsole)
	cfg := e.ca.Verifier.cfg
	cfg.LIRAudience = cfg.Audience
	if _, err := NewConsoleVerifier(cfg); err == nil {
		t.Error("same tool id accepted for both audiences")
	}
}
