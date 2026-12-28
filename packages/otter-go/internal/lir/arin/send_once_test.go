// Tests that one attempt puts the request on the wire at most once.
// Go's HTTP/2 client resends after REFUSED_STREAM and GOAWAY without
// telling the caller, so these count requests on the server.
package arin

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// h2Refuser is a minimal HTTP/2 server. It reads each request to its
// end and then answers with one frame that makes Go's client resend.
type h2Refuser struct {
	url      string
	roots    *http.Transport // trusts the server's certificate
	requests atomic.Int32
}

const (
	h2FrameHeaders  = 0x1
	h2FrameRST      = 0x3
	h2FrameSettings = 0x4
	h2FrameGoAway   = 0x7
	h2EndStream     = 0x1
	h2RefusedStream = 0x7
)

func newH2Refuser(t *testing.T, goAway bool) *h2Refuser {
	t.Helper()
	// Borrow httptest's certificate and a transport that trusts it.
	donor := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(donor.Close)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: donor.TLS.Certificates, NextProtos: []string{"h2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	tr := donor.Client().Transport.(*http.Transport).Clone()
	tr.ForceAttemptHTTP2 = true
	s := &h2Refuser{url: "https://" + ln.Addr().String(), roots: tr}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn, goAway)
		}
	}()
	return s
}

func (s *h2Refuser) serve(conn net.Conn, goAway bool) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.CopyN(io.Discard, conn, int64(len("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"))); err != nil {
		return
	}
	frame := func(kind byte, stream uint32, payload ...byte) error {
		h := make([]byte, 9, 9+len(payload))
		h[2], h[3] = byte(len(payload)), kind
		binary.BigEndian.PutUint32(h[5:], stream)
		_, err := conn.Write(append(h, payload...))
		return err
	}
	if frame(h2FrameSettings, 0) != nil {
		return
	}
	for {
		var h [9]byte
		if _, err := io.ReadFull(conn, h[:]); err != nil {
			return
		}
		if _, err := io.CopyN(io.Discard, conn, int64(h[0])<<16|int64(h[1])<<8|int64(h[2])); err != nil {
			return
		}
		if h[3] == h2FrameHeaders {
			s.requests.Add(1)
		}
		if h[3] > h2FrameHeaders || h[4]&h2EndStream == 0 {
			continue // only HEADERS and DATA can end the request
		}
		if goAway {
			_ = frame(h2FrameGoAway, 0, make([]byte, 8)...) // last stream 0: nothing processed
			_, _ = io.Copy(io.Discard, conn)
			return
		}
		if frame(h2FrameRST, binary.BigEndian.Uint32(h[5:]), 0, 0, 0, h2RefusedStream) != nil {
			return
		}
	}
}

func TestSendOnce_InjectedHTTP2Client(t *testing.T) {
	for name, goAway := range map[string]bool{"refused stream": false, "goaway": true} {
		t.Run(name, func(t *testing.T) {
			directions(t, func(t *testing.T, call func(*Client) error, lost error) {
				srv := newH2Refuser(t, goAway)
				c := NewClient(leakConfig(srv.url), &http.Client{Transport: srv.roots, Timeout: 2 * time.Second})
				assertSafeErr(t, call(c), lost, "stopped from sending the request again")
				if n := srv.requests.Load(); n != 1 {
					t.Errorf("server received %d requests, want 1", n)
				}
			})
		})
	}
}

// bothProtocols serves a valid submit reply over HTTP/1.1 and HTTP/2,
// and records what clients offer in the TLS handshake and then use.
type bothProtocols struct {
	*httptest.Server
	mu       sync.Mutex
	offered  [][]string
	requests []string
}

func newBothProtocols(t *testing.T) *bothProtocols {
	t.Helper()
	s := &bothProtocols{}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, r.Proto)
		s.mu.Unlock()
		_, _ = io.WriteString(w, "<net><handle>NET-1</handle></net>")
	}))
	s.EnableHTTP2 = true
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.TLS = &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		s.mu.Lock()
		s.offered = append(s.offered, h.SupportedProtos)
		s.mu.Unlock()
		return nil, nil
	}}
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

// trust adds the server's root certificate to tr and changes nothing
// else: replacing the TLS config would hide what tr offers.
func (s *bothProtocols) trust(tr *http.Transport) *http.Transport {
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	tr.TLSClientConfig.RootCAs = x509.NewCertPool()
	tr.TLSClientConfig.RootCAs.AddCert(s.Certificate())
	return tr
}

// assertHTTP1 submits and removes through tr.
func (s *bothProtocols) assertHTTP1(t *testing.T, tr *http.Transport) {
	t.Helper()
	directions(t, func(t *testing.T, call func(*Client) error, _ error) {
		s.mu.Lock()
		s.offered, s.requests = nil, nil
		s.mu.Unlock()
		if err := call(NewClient(leakConfig(s.URL), &http.Client{Transport: tr})); err != nil {
			t.Errorf("call failed: %v", err)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if want := [][]string{{"http/1.1"}}; !reflect.DeepEqual(s.offered, want) {
			t.Errorf("client offered %v, want %v", s.offered, want)
		}
		if want := []string{"HTTP/1.1"}; !reflect.DeepEqual(s.requests, want) {
			t.Errorf("server received %v, want %v", s.requests, want)
		}
	})
}

// The default client must work with a server that offers HTTP/2, without
// using it.
func TestDefaultTransport_ServerOffersHTTP2(t *testing.T) {
	srv := newBothProtocols(t)
	srv.assertHTTP1(t, srv.trust(defaultTransport.Clone()))

	for _, h := range []*http.Client{nil, {}} {
		if got := NewClient(Config{}, h).http.Transport.(noRedirect).base; got != http.RoundTripper(defaultTransport) {
			t.Errorf("NewClient(%v) uses transport %T, want defaultTransport", h, got)
		}
	}
}

// http.Transport sets up HTTP/2 lazily, so a copy could depend on what
// the original did before. It must not, and the original must keep
// HTTP/2 for its other users.
func TestHTTP1Transport_IndependentOfBase(t *testing.T) {
	use := func(t *testing.T, srv *bothProtocols, base *http.Transport) {
		t.Helper()
		resp, err := (&http.Client{Transport: base}).Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.Proto != "HTTP/2.0" {
			t.Errorf("base transport used %s, want HTTP/2.0", resp.Proto)
		}
	}
	newBase := func(srv *bothProtocols) *http.Transport {
		return srv.trust(&http.Transport{ForceAttemptHTTP2: true})
	}
	t.Run("copied before first use", func(t *testing.T) {
		srv := newBothProtocols(t)
		base := newBase(srv)
		tr := http1Transport(base)
		use(t, srv, base)
		srv.assertHTTP1(t, tr)
	})
	t.Run("copied after first use", func(t *testing.T) {
		srv := newBothProtocols(t)
		base := newBase(srv)
		use(t, srv, base)
		tr := http1Transport(base)
		srv.assertHTTP1(t, tr)
		use(t, srv, base)
	})
	t.Run("no TLS config", func(t *testing.T) {
		srv := newBothProtocols(t)
		// With HTTP/2 off, Clone leaves the TLS config nil.
		base := &http.Transport{Protocols: new(http.Protocols)}
		base.Protocols.SetHTTP1(true)
		srv.assertHTTP1(t, srv.trust(http1Transport(base)))
		if base.TLSClientConfig != nil {
			t.Error("base transport was changed")
		}
	})
}

// Everything but the protocols must stay as in http.DefaultTransport.
func TestDefaultTransport_KeepsOtherSettings(t *testing.T) {
	std := http.DefaultTransport.(*http.Transport).Clone()
	got := defaultTransport.Clone()
	if got.Proxy == nil || got.DialContext == nil {
		t.Error("proxy or dialer missing")
	}
	if got.TLSHandshakeTimeout != std.TLSHandshakeTimeout || got.ExpectContinueTimeout != std.ExpectContinueTimeout {
		t.Error("timeouts differ from http.DefaultTransport")
	}
	want := &tls.Config{}
	if std.TLSClientConfig != nil {
		want = std.TLSClientConfig
	}
	want.NextProtos = []string{"http/1.1"}
	if !reflect.DeepEqual(got.TLSClientConfig, want) {
		t.Errorf("TLS config = %+v, want %+v", got.TLSClientConfig, want)
	}
}

// HTTP/1.1: a dropped connection must not cause a resend, on a fresh
// connection or on one the caller's client had kept open.
func TestSendOnce_HTTP1DroppedConnection(t *testing.T) {
	for name, warm := range map[string]bool{"fresh connection": false, "kept-alive connection": true} {
		t.Run(name, func(t *testing.T) {
			directions(t, func(t *testing.T, call func(*Client) error, lost error) {
				var requests atomic.Int32
				srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasPrefix(r.URL.Path, "/rest/") {
						requests.Add(1)
						dropConn(w, r)
					}
				}))
				srv.Config.ErrorLog = log.New(io.Discard, "", 0)
				srv.Start()
				defer srv.Close()
				var h *http.Client
				if warm {
					h = srv.Client()
					resp, err := h.Get(srv.URL + "/warm")
					if err != nil {
						t.Fatal(err)
					}
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				assertSafeErr(t, call(NewClient(leakConfig(srv.URL), h)), lost, "http: host 127.0.0.1")
				if n := requests.Load(); n != 1 {
					t.Errorf("server received %d requests, want 1", n)
				}
			})
		})
	}
}
