package centralclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/usg-dcim/packages/badger/internal/config"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type ca struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newCA(t *testing.T, name string) *ca {
	t.Helper()
	key := newKey(t)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &ca{cert, key}
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// writeClient writes a client certificate for cn as tls.crt and tls.key.
func (c *ca) writeClient(t *testing.T, dir, cn string) {
	t.Helper()
	key := newKey(t)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, c.cert, &key.PublicKey, c.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	writePEM(t, filepath.Join(dir, "tls.crt"), "CERTIFICATE", der)
	writePEM(t, filepath.Join(dir, "tls.key"), "PRIVATE KEY", keyDER)
}

func writePEM(t *testing.T, path, kind string, der []byte) {
	t.Helper()
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newServer answers with the CN of the client certificate, or "none".
func newServer(t *testing.T, mode tls.ClientAuthType, clientCA *ca) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cn := "none"
		if len(r.TLS.PeerCertificates) > 0 {
			cn = r.TLS.PeerCertificates[0].Subject.CommonName
		}
		_, _ = io.WriteString(w, cn)
	}))
	pool := x509.NewCertPool()
	pool.AddCert(clientCA.cert)
	srv.TLS = &tls.Config{ClientAuth: mode, ClientCAs: pool}
	srv.Config.ErrorLog = slog.NewLogLogger(quiet.Handler(), slog.LevelDebug)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func mtlsConfig(t *testing.T, dir string, srv *httptest.Server) *config.Config {
	t.Helper()
	caFile := filepath.Join(dir, "ca.crt")
	writePEM(t, caFile, "CERTIFICATE", srv.Certificate().Raw)
	return &config.Config{IngestURL: srv.URL, Mtls: config.Mtls{
		Enabled: true, CABundle: caFile,
		ClientCert: filepath.Join(dir, "tls.crt"), ClientKey: filepath.Join(dir, "tls.key"),
	}}
}

func get(t *testing.T, c *http.Client, url string) (string, error) {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

func mustGet(t *testing.T, c *http.Client, url, want string) {
	t.Helper()
	got, err := get(t, c, url)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("server saw client %q, want %q", got, want)
	}
}

func TestPresentsAndRenewsClientCert(t *testing.T) {
	dir, clientCA := t.TempDir(), newCA(t, "clients")
	clientCA.writeClient(t, dir, "first")
	srv := newServer(t, tls.RequireAndVerifyClientCert, clientCA)
	c, err := New(mtlsConfig(t, dir, srv), quiet)
	if err != nil {
		t.Fatal(err)
	}
	mustGet(t, c, srv.URL, "first")

	clientCA.writeClient(t, dir, "second")
	c.CloseIdleConnections()
	mustGet(t, c, srv.URL, "second")

	// Half-written renewal: keep the last good pair.
	if err := os.WriteFile(filepath.Join(dir, "tls.key"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c.CloseIdleConnections()
	mustGet(t, c, srv.URL, "second")
}

func TestCertFromUntrustedCA(t *testing.T) {
	dir, trusted := t.TempDir(), newCA(t, "trusted")
	newCA(t, "other").writeClient(t, dir, "collector")

	t.Run("not sent when optional", func(t *testing.T) {
		srv := newServer(t, tls.VerifyClientCertIfGiven, trusted)
		c, err := New(mtlsConfig(t, dir, srv), quiet)
		if err != nil {
			t.Fatal(err)
		}
		mustGet(t, c, srv.URL, "none")
	})
	t.Run("refused when required", func(t *testing.T) {
		srv := newServer(t, tls.RequireAndVerifyClientCert, trusted)
		c, err := New(mtlsConfig(t, dir, srv), quiet)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := get(t, c, srv.URL); err == nil {
			t.Fatal("want a TLS error")
		}
	})
}

func TestVerifiesServer(t *testing.T) {
	dir, clientCA := t.TempDir(), newCA(t, "clients")
	clientCA.writeClient(t, dir, "collector")
	srv := newServer(t, tls.RequireAndVerifyClientCert, clientCA)
	cfg := mtlsConfig(t, dir, srv)
	writePEM(t, cfg.Mtls.CABundle, "CERTIFICATE", clientCA.cert.Raw) // not the server's issuer
	c, err := New(cfg, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := get(t, c, srv.URL); err == nil {
		t.Fatal("accepted a server certificate outside ca_bundle")
	}
}

func TestRefusesBadConfig(t *testing.T) {
	dir := t.TempDir()
	newCA(t, "clients").writeClient(t, dir, "collector")
	junk := filepath.Join(dir, "junk")
	if err := os.WriteFile(junk, []byte("not a cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		edit func(*config.Config)
		want string
	}{
		"no key":              {func(c *config.Config) { c.Mtls.ClientKey = "" }, "client_key"},
		"missing cert file":   {func(c *config.Config) { c.Mtls.ClientCert = filepath.Join(dir, "nope") }, "client certificate"},
		"missing bundle":      {func(c *config.Config) { c.Mtls.CABundle = filepath.Join(dir, "nope") }, "ca_bundle"},
		"bundle without cert": {func(c *config.Config) { c.Mtls.CABundle = junk }, "ca_bundle"},
		"plain telemetry":     {func(c *config.Config) { c.TelemetryURL = "http://heron:8100" }, "https"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := &config.Config{IngestURL: "https://central", Mtls: config.Mtls{
				Enabled: true, ClientCert: filepath.Join(dir, "tls.crt"), ClientKey: filepath.Join(dir, "tls.key"),
			}}
			tc.edit(cfg)
			if _, err := New(cfg, quiet); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error about %q", err, tc.want)
			}
		})
	}
	if _, err := New(&config.Config{IngestURL: "http://central"}, quiet); err != nil {
		t.Fatalf("mtls disabled: %v", err)
	}
}
