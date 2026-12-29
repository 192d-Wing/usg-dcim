package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

// Builds and runs the real lir and otter-go processes, because the other
// tests never execute either main(): the console audience each one accepts,
// that only lir serves the LIR API, otter-go's LIR tool switch and issuer
// check, and lir's audit store.
func TestBinaries_Live(t *testing.T) {
	db := newLiveDB(t)
	bin := t.TempDir()
	build := exec.Command("go", "build", "-o", bin, ".", "../otter-go")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := key.PublicKey.Bytes() // 04||x||y
	if err != nil {
		t.Fatal(err)
	}
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "EC", "crv": "P-256", "kid": "k1", "use": "sig", "alg": "ES256",
			"x": base64.RawURLEncoding.EncodeToString(pub[1:33]), "y": base64.RawURLEncoding.EncodeToString(pub[33:65]),
		}}})
	}))
	defer jwks.Close()
	db.exec(`UPDATE users SET sso_subject = 'kc-1' WHERE id = $1`, db.user([]string{"*"}, uuid.Nil))

	// environ is all a process gets, so nothing leaks in from the developer's
	// shell. role is applied by the server at connect, as SET ROLE would be.
	c := db.owner.Config().ConnConfig
	environ := func(addr, role string, extra ...string) []string {
		dsn := "host=" + c.Host + " port=" + strconv.Itoa(int(c.Port)) + " user=" + c.User + " password=" + c.Password + " dbname=" + c.Database
		if role != "" {
			dsn += " role=" + role
		}
		return append([]string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"),
			"LIR_ADDR=" + addr, "OTTER_GO_ADDR=" + addr, "DCIM_POSTGRES_DSN_RAW=" + dsn, "DCIM_JWT_SECRET=" + testSecret,
			"OTTER_AUTH_MODE=both", "OTTER_CONSOLE_ISSUER=https://console.test", "OTTER_CONSOLE_REQUIRED_ACR=urn:test:cac",
			"OTTER_CONSOLE_JWKS_URL=" + jwks.URL, "OTTER_CONSOLE_JWKS_ALLOW_HTTP=true",
		}, extra...)
	}
	logs := map[string]*syncBuffer{} // by address
	start := func(name, role string, extra ...string) string {
		t.Helper()
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		_ = l.Close()
		cmd := exec.Command(filepath.Join(bin, name))
		cmd.Env = environ(addr, role, extra...)
		out := &syncBuffer{}
		logs["http://"+addr] = out
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			if err := cmd.Wait(); err != nil {
				t.Errorf("%s did not stop cleanly: %v\n%s", name, err, out)
			}
		})
		for range 100 {
			if resp, err := http.Get("http://" + addr + "/readyz"); err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == 200 {
					return "http://" + addr
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("%s did not become ready", name)
		return ""
	}
	// ask signs in with a console assertion for aud, or not at all without one.
	ask := func(method, url, aud, body string) (int, string) {
		t.Helper()
		now := time.Now()
		tok := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
			"iss": "https://console.test", "aud": aud, "sub": "kc-1", "acr": "urn:test:cac", "sid": "s", "jti": uuid.NewString(),
			"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(time.Minute).Unix(),
		})
		tok.Header["typ"], tok.Header["kid"] = "console-assertion+jwt", "k1"
		s, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(method, url, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if aud != "" {
			req.Header.Set(auth.ConsoleAssertionHeader, s)
		}
		req.Header.Set(auth.CSRFHeader, "1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		answer, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(answer)
	}
	do := func(method, url, aud, body string) int {
		t.Helper()
		code, _ := ask(method, url, aud, body)
		return code
	}

	lir := start("lir", "dcim_lir")
	// The default: no LIR tool id.
	plain := start("otter-go", "")
	both := start("otter-go", "", "OTTER_CONSOLE_LIR_TOOL_ID=lir")
	const pools, orgs, sites = "/api/v1/lir/pools", "/api/v1/organizations", "/api/v1/inventory/sites"
	for _, tc := range []struct {
		name, url, aud string
		want           int
	}{
		{"lir", lir + pools, "lir", 200},
		{"lir", lir + pools, "dcim", 401},
		{"otter-go", plain + orgs, "dcim", 200},
		{"otter-go", plain + orgs, "lir", 401},
		{"otter-go with the LIR tool", both + orgs, "lir", 200},
		{"otter-go with the LIR tool", both + orgs, "dcim", 200},
		{"otter-go with the LIR tool", both + sites, "lir", 401},
		{"otter-go with the LIR tool", both + sites, "dcim", 200},
	} {
		if got := do("GET", tc.url, tc.aud, ""); got != tc.want {
			t.Errorf("%s, %s with aud=%s: %d, want %d", tc.name, tc.url, tc.aud, got, tc.want)
		}
	}

	// otter-go has no LIR route. The text is the router's own: lir's
	// answer for a missing record is a 404 too, but in JSON.
	for _, rt := range lirRoutes {
		path := "/api/v1/lir" + strings.NewReplacer("{id}", uuid.NewString(), "{supernet_id}", uuid.NewString()).Replace(rt.path)
		for name, url := range map[string]string{"otter-go": plain, "otter-go with the LIR tool": both} {
			for _, aud := range []string{"", "dcim", "lir"} {
				if code, body := ask(rt.method, url+path, aud, ""); code != 404 || body != "404 page not found\n" {
					t.Errorf("%s, %s %s with aud=%q: %d %s, want no such route", name, rt.method, rt.path, aud, code, body)
				}
			}
		}
	}

	// A write through the real process leaves an audit row.
	const pool = `{"name":"P","slug":"p","ip_family":4,"min_prefix_length":25,"max_prefix_length":30}`
	if got := do("POST", lir+pools, "lir", pool); got != 201 {
		t.Fatalf("create pool: %d", got)
	}
	if n := scan[int](db, `SELECT count(*) FROM audit_log WHERE action = 'lir.pool.create'`); n != 1 {
		t.Errorf("%d audit rows for the new pool, want 1", n)
	}

	// The log ties the database error behind a fixed answer to its request.
	const org = `{"name":"O","address_line1":"1 Test St","city":"T","country":"US","admin_poc_name":"A","admin_poc_email":"a@example.test",
		"tech_poc_name":"A","tech_poc_email":"a@example.test","abuse_poc_name":"A","abuse_poc_email":"a@example.test"}`
	if got := do("POST", plain+orgs, "dcim", org); got != 201 {
		t.Fatalf("create organization: %d", got)
	}
	for _, tc := range []struct{ url, path, aud, body string }{
		{lir, pools, "lir", pool},
		{plain, orgs, "dcim", org},
	} {
		if got := do("POST", tc.url+tc.path+"?q=query-value", tc.aud, tc.body); got != 409 {
			t.Errorf("%s: the same again: %d, want 409", tc.path, got)
		}
		db.eventually("the log line", func() bool { return strings.Contains(logs[tc.url].String(), "request_failed") })
		_, line, _ := strings.Cut(logs[tc.url].String(), `"msg":"request_failed"`)
		if !strings.Contains(line, `"sqlstate":"23505"`) || !strings.Contains(line, `"request_id":"`) ||
			!strings.Contains(line, `"method":"POST","route":"`+tc.path) || strings.Contains(line, "query-value") {
			t.Errorf("%s logged %s", tc.path, line)
		}
	}

	// Audit rows name the address the nearest proxy saw.
	for _, tc := range []struct{ name, url, header, action string }{
		{"lir", lir + pools, auth.ConsoleAssertionHeader, "auth.console_reject"},
		{"otter-go", plain + "/api/v1/auth/login", "X-Unused", "auth.login"},
	} {
		client := map[string]string{"lir": "198.51.100.7", "otter-go": "198.51.100.8"}[tc.name]
		req, err := http.NewRequest("POST", tc.url, strings.NewReader(`{"email":"nobody@example.test","password":"x"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(tc.header, "not-an-assertion")
		req.Header.Set("X-Forwarded-For", "203.0.113.1, "+client)
		req.Header.Set("X-Real-IP", "203.0.113.1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if n := scan[int](db, `SELECT count(*) FROM audit_log WHERE action = $1 AND actor_ip = $2`, tc.action, client); resp.StatusCode != 401 || n != 1 {
			t.Errorf("%s: %d, %d audit rows from %s, want 401 and 1", tc.name, resp.StatusCode, n, client)
		}
	}

	// The body limits as main() wires them.
	for _, tc := range []struct {
		url  string
		size int
		want int
	}{
		{lir + pools, 1<<20 + 1, 413},
		{plain + "/api/v1/auth/tokens", 1<<20 + 1, 413},
		{plain + "/api/v1/ipam/subnets/bulk", 1<<20 + 1, 400},
		{plain + "/api/v1/ipam/subnets/bulk", 16<<20 + 1, 413},
	} {
		if got := do("POST", tc.url, map[bool]string{true: "lir", false: "dcim"}[strings.HasPrefix(tc.url, lir)], strings.Repeat("a", tc.size)); got != tc.want {
			t.Errorf("%d bytes to %s: %d, want %d", tc.size, tc.url, got, tc.want)
		}
	}

	// Both refuse to start when the console trusts another identity provider.
	for _, name := range []string{"lir", "otter-go"} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, filepath.Join(bin, name))
		cmd.Env = environ("127.0.0.1:0", "", "DCIM_OIDC_ISSUER=https://idp.test", "OTTER_CONSOLE_UPSTREAM_ISSUER=https://other.test")
		out, err := cmd.CombinedOutput()
		if err == nil || ctx.Err() != nil || !strings.Contains(string(out), "console_auth_init_failed") {
			t.Errorf("%s started with two different issuers: %v\n%s", name, err, out)
		}
		cancel()
	}

	// And with a proxy list they cannot read.
	for _, name := range []string{"lir", "otter-go"} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, filepath.Join(bin, name))
		cmd.Env = environ("127.0.0.1:0", "", "DCIM_TRUSTED_PROXIES=10.0.0.0/8,proxy.test")
		out, err := cmd.CombinedOutput()
		if err == nil || ctx.Err() != nil || !strings.Contains(string(out), "trusted_proxies_invalid") {
			t.Errorf("%s started with an invalid proxy list: %v\n%s", name, err, out)
		}
		cancel()
	}
}

// syncBuffer collects a running process's output.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
