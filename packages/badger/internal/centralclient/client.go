// Package centralclient builds the HTTP client badger uses for everything
// it sends to central: telemetry (heron or the API), heartbeats and the
// DNS agent. It applies the `mtls:` block of the collector config.
package centralclient

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/usg-dcim/packages/badger/internal/config"
)

const (
	requestTimeout = 30 * time.Second
	expiryWarning  = 14 * 24 * time.Hour
)

// New returns the client for central. With mTLS enabled it fails on a
// missing or unusable file, or when telemetry would not use TLS, rather
// than running without the protection the operator asked for.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: IA-3 (Device Identification and Authentication) — client certificate for the collector
// - NIST 800-53: SC-8 (Transmission Confidentiality and Integrity) — TLS 1.2+ with server verification
func New(cfg *config.Config, log *slog.Logger) (*http.Client, error) {
	if !cfg.Mtls.Enabled {
		return &http.Client{Timeout: requestTimeout}, nil
	}
	m := cfg.Mtls
	if m.ClientCert == "" || m.ClientKey == "" {
		return nil, errors.New("mtls.enabled needs client_cert and client_key")
	}
	if !isHTTPS(cfg.TelemetryEndpoint()) {
		return nil, fmt.Errorf("mtls.enabled needs an https telemetry URL, got %s", cfg.TelemetryEndpoint())
	}
	if !isHTTPS(cfg.HeartbeatEndpoint()) {
		log.Warn("mtls_not_used_for_ingest_url", "hint", "ingest_url is not https; heartbeats and the API token are sent unencrypted")
	}

	src := &certSource{certFile: m.ClientCert, keyFile: m.ClientKey, log: log}
	if err := src.reload(); err != nil {
		return nil, fmt.Errorf("mtls client certificate: %w", err)
	}

	tlsCfg := &tls.Config{
		MinVersion:           tls.VersionTLS12,
		GetClientCertificate: src.get,
	}
	if m.CABundle != "" {
		pem, err := os.ReadFile(m.CABundle)
		if err != nil {
			return nil, fmt.Errorf("mtls ca_bundle: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("mtls ca_bundle: no certificates in %s", m.CABundle)
		}
		tlsCfg.RootCAs = pool
	}

	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsCfg
	return &http.Client{Timeout: requestTimeout, Transport: tr}, nil
}

func isHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https"
}

// certSource reads the key pair from disk on every TLS handshake, so a
// renewed certificate is used without a restart. Connections are reused,
// so handshakes are rare.
type certSource struct {
	certFile, keyFile string
	log               *slog.Logger

	mu   sync.Mutex
	last *tls.Certificate
}

func (s *certSource) reload() error {
	cert, err := tls.LoadX509KeyPair(s.certFile, s.keyFile)
	if err != nil {
		return err
	}
	if s.last == nil || !cert.Leaf.Equal(s.last.Leaf) {
		s.log.Info("client_cert_loaded", "subject", cert.Leaf.Subject.String(), "not_after", cert.Leaf.NotAfter)
	}
	s.last = &cert
	return nil
}

func (s *certSource) get(req *tls.CertificateRequestInfo) (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The two files cannot be replaced in one step, so a failed read may
	// just be a renewal in progress. Keep using the last good pair.
	if err := s.reload(); err != nil {
		s.log.Warn("client_cert_reload_failed", "err", err)
	}
	if left := time.Until(s.last.Leaf.NotAfter); left < expiryWarning {
		s.log.Warn("client_cert_expiring", "not_after", s.last.Leaf.NotAfter, "expired", left <= 0)
	}
	// A server that trusts other CAs (such as an ingress in front of the
	// API that asks for user certificates) would reject ours, so send none.
	if err := req.SupportsCertificate(s.last); err != nil {
		s.log.Warn("client_cert_not_sent", "reason", err.Error())
		return &tls.Certificate{}, nil
	}
	return s.last, nil
}
