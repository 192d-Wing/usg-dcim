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
	"syscall"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

// Builds and runs the real lir and otter-go processes, because the other
// tests never execute either main(): the console audience each one accepts,
// otter-go's LIR tool switch and issuer check, and lir's audit store.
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
		var logs strings.Builder
		cmd.Stdout, cmd.Stderr = &logs, &logs
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			if err := cmd.Wait(); err != nil {
				t.Errorf("%s did not stop cleanly: %v\n%s", name, err, &logs)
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
	do := func(method, url, aud, body string) int {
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
		req.Header.Set(auth.ConsoleAssertionHeader, s)
		req.Header.Set(auth.CSRFHeader, "1")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}

	lir := start("lir", "dcim_lir")
	// The default: no LIR tool id, so otter-go answers as before this service existed.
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
		{"otter-go with the LIR tool", both + pools, "lir", 401},
		{"otter-go with the LIR tool", both + sites, "lir", 401},
		{"otter-go with the LIR tool", both + sites, "dcim", 200},
	} {
		if got := do("GET", tc.url, tc.aud, ""); got != tc.want {
			t.Errorf("%s, %s with aud=%s: %d, want %d", tc.name, tc.url, tc.aud, got, tc.want)
		}
	}

	// A write through the real process leaves an audit row.
	if got := do("POST", lir+pools, "lir", `{"name":"P","slug":"p","ip_family":4,"min_prefix_length":25,"max_prefix_length":30}`); got != 201 {
		t.Fatalf("create pool: %d", got)
	}
	if n := scan[int](db, `SELECT count(*) FROM audit_log WHERE action = 'lir.pool.create'`); n != 1 {
		t.Errorf("%d audit rows for the new pool, want 1", n)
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
}
