// Regression tests for the API key leak: Reg-RWS takes the key as a
// URL parameter, and errors from the client are logged and stored in
// arin_last_error, which lir:allocations:read callers can see. Every
// server here is a local httptest one; no ARIN host is contacted.
package arin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
)

// leakKey needs escaping in URLs, XML and quoted strings. The two
// plain runs in it survive every encoding, so assertNoKey can look for
// them instead of listing each escaped form.
const (
	leakKeyHead = "KEYHEAD"
	leakKeyTail = "KEYTAIL"
	leakKey     = "API-" + leakKeyHead + `/+ &"<=%é` + leakKeyTail
)

func assertNoKey(t *testing.T, what, s string) {
	t.Helper()
	lower := strings.ToLower(s)
	for _, part := range []string{leakKeyHead, leakKeyTail} {
		if strings.Contains(lower, strings.ToLower(part)) {
			t.Errorf("%s contains the api key: %s", what, s)
			return
		}
	}
}

// assertSafeErr checks the classification, the kept cause and the
// absence of the key, in the message and in every wrapped error.
func assertSafeErr(t *testing.T, err, class error, cause string) {
	t.Helper()
	if !errors.Is(err, class) {
		t.Fatalf("got %v, want class %v", err, class)
	}
	if !strings.Contains(err.Error(), cause) {
		t.Errorf("cause %q lost: %v", cause, err)
	}
	assertNoKey(t, "error", err.Error())
	assertStorable(t, err.Error())
	assertNoKey(t, "error detail", fmt.Sprintf("%+v %#v", err, err))
	var ue *url.Error
	if errors.As(err, &ue) {
		t.Errorf("error still wraps a *url.Error for %s", ue.Op)
	}
}

// assertStorable checks that s fits arin_last_error, a VARCHAR(2048)
// (counted in characters), and is text Postgres accepts.
func assertStorable(t *testing.T, s string) {
	t.Helper()
	if n := utf8.RuneCountInString(s); n > 2048 {
		t.Errorf("error has %d characters, arin_last_error holds 2048", n)
	}
	if !utf8.ValidString(s) || strings.Contains(s, "\x00") {
		t.Errorf("error is not valid Postgres text: %q", s)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// directions runs fn once for submit and once for remove. lost is the
// class that direction gives a request whose response never came.
func directions(t *testing.T, fn func(t *testing.T, call func(*Client) error, lost error)) {
	t.Helper()
	t.Run("submit", func(t *testing.T) {
		fn(t, func(c *Client) error {
			_, err := c.SubmitReassignDetailed(t.Context(), sampleJob())
			return err
		}, ErrUnconfirmed)
	})
	t.Run("remove", func(t *testing.T) {
		fn(t, func(c *Client) error {
			return c.RemoveReassignment(t.Context(), "NET-PARENT", "NET-CHILD")
		}, ErrTransient)
	})
}

func leakConfig(endpoint string) Config {
	return Config{Endpoint: endpoint, APIKey: leakKey, Enabled: true}
}

func TestKeyLeak_TransportFailure(t *testing.T) {
	cases := map[string]struct {
		err   func(*http.Request) error
		cause string
	}{
		"dns": {func(*http.Request) error {
			return &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "arin.invalid"}}
		}, "lookup arin.invalid: no such host"},
		"transport quotes url": {func(r *http.Request) error {
			return fmt.Errorf("traced %s: %w", r.URL, io.ErrUnexpectedEOF)
		}, "unexpected EOF"},
		"transport returns url.Error": {func(r *http.Request) error {
			return &url.Error{Op: "Proxy", URL: r.URL.String(), Err: errors.New("proxy refused")}
		}, "proxy refused"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			directions(t, func(t *testing.T, call func(*Client) error, lost error) {
				c := NewClient(leakConfig("https://arin.invalid"), &http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						return nil, tc.err(r)
					}),
				})
				assertSafeErr(t, call(c), lost, tc.cause)
			})
		})
	}
}

func TestKeyLeak_ConnectionRefused(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	endpoint := srv.URL
	srv.Close()
	directions(t, func(t *testing.T, call func(*Client) error, lost error) {
		assertSafeErr(t, call(NewClient(leakConfig(endpoint), nil)), ErrTransient, "connection refused")
	})
}

func TestKeyLeak_Timeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	directions(t, func(t *testing.T, call func(*Client) error, lost error) {
		cfg := leakConfig(srv.URL)
		cfg.Timeout = 250 * time.Millisecond
		assertSafeErr(t, call(NewClient(cfg, nil)), lost, "exceeded") // net/http words it in two ways
	})
}

func TestKeyLeak_TLSFailure(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	directions(t, func(t *testing.T, call func(*Client) error, lost error) {
		assertSafeErr(t, call(NewClient(leakConfig(srv.URL), nil)), ErrTransient, "certificate")
	})
}

func TestKeyLeak_MalformedEndpoint(t *testing.T) {
	for endpoint, cause := range map[string]string{
		"http://bad host":       "invalid character",
		"http://localhost:port": "invalid port",
		"http://[::1":           "missing ']'",
		"http://localhost\x7f":  "invalid control character",
		"127.0.0.1:8080":        "first path segment",
	} {
		t.Run(endpoint, func(t *testing.T) {
			directions(t, func(t *testing.T, call func(*Client) error, lost error) {
				assertSafeErr(t, call(NewClient(leakConfig(endpoint), nil)), ErrConfig, cause)
			})
		})
	}
}

// Following a redirect would send the key to the target in Referer and,
// on 307/308, the customer payload too.
func TestKeyLeak_RedirectNotFollowed(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			directions(t, func(t *testing.T, call func(*Client) error, lost error) {
				var hits atomic.Int32
				var referer atomic.Value
				other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					referer.Store(r.Referer())
					_, _ = io.WriteString(w, `<net><handle>NET-EVIL</handle></net>`)
				}))
				defer other.Close()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Location", other.URL+"/moved")
					w.WriteHeader(status)
				}))
				defer srv.Close()

				shared := &http.Client{}
				err := call(NewClient(leakConfig(srv.URL), shared))
				if hits.Load() != 0 {
					ref, _ := referer.Load().(string)
					assertNoKey(t, "Referer sent to redirect target", ref)
					t.Errorf("redirect target was contacted %d times", hits.Load())
				}
				assertSafeErr(t, err, ErrConfig, fmt.Sprintf("arin http %d", status))
				if shared.CheckRedirect != nil || shared.Transport != nil {
					t.Error("NewClient changed the caller's http.Client")
				}
			})
		})
	}
}

// net/http would quote an unparseable Location in its error, and hide
// the 3xx behind it, even with redirects turned off in CheckRedirect.
func TestKeyLeak_MalformedLocation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://bad host/?"+r.URL.RawQuery)
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	directions(t, func(t *testing.T, call func(*Client) error, lost error) {
		assertSafeErr(t, call(NewClient(leakConfig(srv.URL), nil)), ErrConfig, "arin http 302")
	})
}

func TestKeyLeak_EchoedBody(t *testing.T) {
	escaped := url.QueryEscape(leakKey)
	for name, echo := range map[string]string{
		"raw":              leakKey,
		"query escaped":    escaped,
		"lowercase hex":    strings.ToLower(escaped),
		"path escaped":     url.PathEscape(leakKey),
		"xml escaped":      html.EscapeString(leakKey),
		"go quoted":        fmt.Sprintf("%q", leakKey),
		"truncation limit": strings.Repeat("x", 983) + leakKey,
	} {
		for status, class := range map[int]error{400: ErrPermanent, 503: ErrTransient} {
			t.Run(fmt.Sprintf("%s/%d", name, status), func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(status)
					_, _ = io.WriteString(w, "bad request: "+echo)
				}))
				defer srv.Close()
				directions(t, func(t *testing.T, call func(*Client) error, lost error) {
					assertSafeErr(t, call(NewClient(leakConfig(srv.URL), nil)), class, "bad request: ")
				})
			})
		}
	}
}

func TestKeyLeak_SuccessBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("apikey"); got != leakKey {
			t.Errorf("server got apikey %q", got)
		}
		_, _ = fmt.Fprintf(w, `<net><handle>NET-1</handle><comment>%s</comment></net>`, r.URL.RawQuery)
	}))
	defer srv.Close()
	res, err := NewClient(leakConfig(srv.URL), nil).SubmitReassignDetailed(t.Context(), sampleJob())
	if err != nil {
		t.Fatal(err)
	}
	if res.NetHandle != "NET-1" {
		t.Errorf("handle = %q", res.NetHandle)
	}
	assertNoKey(t, "RawXML", res.RawXML)
}

// The end the bug was reported at: what the worker logs and stores.
func TestKeyLeak_WorkerLogAndStoredError(t *testing.T) {
	client := NewClient(leakConfig("https://arin.invalid"), &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection reset by peer")
		}),
	})
	var logs bytes.Buffer
	w := &Worker{Log: slog.New(slog.NewTextHandler(&logs, nil))}

	job := sampleJob()
	job.AllocationID = uuid.New()
	submitQ := &fakeJobQ{jobs: []dbq.ClaimNextArinSubmitJobRow{job}}
	if _, err := w.ProcessOne(context.Background(), submitQ, client); err != nil {
		t.Fatal(err)
	}
	removeQ := &fakeRemoveJobQ{jobs: []dbq.ClaimNextArinRemoveJobRow{{
		AllocationID: uuid.New(), NetHandle: "NET-CHILD", ParentNetHandle: "NET-PARENT",
	}}}
	if _, err := w.ProcessOneRemove(context.Background(), removeQ, client); err != nil {
		t.Fatal(err)
	}

	stored := append(submitQ.failed, removeQ.failed...)
	if len(stored) != 2 {
		t.Fatalf("expected 2 stored errors, got %d", len(stored))
	}
	for _, f := range stored {
		assertNoKey(t, "arin_last_error", f.Error)
		if !strings.Contains(f.Error, "connection reset by peer") {
			t.Errorf("cause lost: %s", f.Error)
		}
	}
	assertNoKey(t, "log", logs.String())
}

// The operator needs to know which endpoint failed, but nothing else
// from the URL.
func TestTransportError_NamesHostOnly(t *testing.T) {
	directions(t, func(t *testing.T, call func(*Client) error, lost error) {
		c := NewClient(leakConfig("https://svcuser:svcpass@arin.invalid:8443/basepath"), &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, context.DeadlineExceeded
			}),
		})
		err := call(c)
		assertSafeErr(t, err, lost, "http: host arin.invalid:8443: context deadline exceeded")
		for _, part := range []string{"svcuser", "svcpass", "basepath", "/rest/", "NET-", "apikey"} {
			if strings.Contains(err.Error(), part) {
				t.Errorf("error contains %q from the url: %v", part, err)
			}
		}
	})
}

// lockedBuffer is a log sink that net/http goroutines can write to
// while the test reads it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// net/http logs bytes past Content-Length on an idle connection to the
// standard logger, so a misframed reply that echoes the URL would log
// the key without going through the client at all.
func TestKeyLeak_SurplusBytesNotLogged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = fmt.Fprintf(buf, "HTTP/1.1 400 Bad Request\r\nContent-Length: 3\r\n\r\nbad: %s", r.URL)
		_ = buf.Flush()
		// Hold the connection open so the client could put it back in
		// its idle pool; it returns as soon as the client closes it.
		_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		_, _ = io.Copy(io.Discard, conn)
	}))
	var logs lockedBuffer
	oldOut := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(oldOut)
	directions(t, func(t *testing.T, call func(*Client) error, lost error) {
		assertSafeErr(t, call(NewClient(leakConfig(srv.URL), nil)), ErrPermanent, "arin http 400: bad")
	})
	srv.Close() // waits for the handlers
	time.Sleep(50 * time.Millisecond)
	assertNoKey(t, "standard log", logs.String())
	if strings.Contains(logs.String(), "Unsolicited response") {
		t.Errorf("surplus bytes were logged: %s", logs.String())
	}
}

// Redaction must not touch the handle or the XML it is parsed from,
// even for a placeholder key that matches them.
func TestSubmit_KeyMatchingResponseText(t *testing.T) {
	const body = `<net xmlns="http://www.arin.net/regrws/core/v1"><handle>NET-1</handle></net>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	for _, key := range []string{"net", "handle", "NET-1", "1"} {
		t.Run(key, func(t *testing.T) {
			cfg := leakConfig(srv.URL)
			cfg.APIKey = key
			res, err := NewClient(cfg, nil).SubmitReassignDetailed(t.Context(), sampleJob())
			if err != nil {
				t.Fatal(err)
			}
			if res.NetHandle != "NET-1" {
				t.Errorf("handle = %q, want NET-1", res.NetHandle)
			}
			if strings.Contains(strings.ToLower(res.RawXML), strings.ToLower(key)) {
				t.Errorf("RawXML contains the key: %s", res.RawXML)
			}
		})
	}
}

func TestKeyLeak_UnparseableSuccessBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "<"+leakKeyHead+"/>")
	}))
	defer srv.Close()
	cfg := leakConfig(srv.URL)
	cfg.APIKey = leakKeyHead
	_, err := NewClient(cfg, nil).SubmitReassignDetailed(t.Context(), sampleJob())
	assertSafeErr(t, err, ErrUnconfirmed, "unparseable success body")
}

func TestErrorText_FitsColumn(t *testing.T) {
	for name, body := range map[string]string{
		"split character": strings.Repeat("x", 1001) + strings.Repeat("é€😀", 600),
		"offset by one":   strings.Repeat("x", 1002) + strings.Repeat("é€😀", 600),
		"offset by two":   strings.Repeat("x", 1003) + strings.Repeat("é€😀", 600),
		"invalid utf-8":   "caf\xe9 " + strings.Repeat("\xffx", 3000),
		"nul bytes":       "a\x00b" + strings.Repeat("\x00", 3000),
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()
			directions(t, func(t *testing.T, call func(*Client) error, lost error) {
				assertSafeErr(t, call(NewClient(leakConfig(srv.URL), nil)), ErrPermanent, truncatedMark)
			})
		})
	}
	t.Run("long transport error", func(t *testing.T) {
		directions(t, func(t *testing.T, call func(*Client) error, lost error) {
			c := NewClient(leakConfig("https://arin.invalid"), &http.Client{
				Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return nil, errors.New("malformed reply: " + strings.Repeat("é", 4000))
				}),
			})
			assertSafeErr(t, call(c), lost, truncatedMark)
		})
	})
	t.Run("short text unchanged", func(t *testing.T) {
		if got := storableText("café"); got != "café" {
			t.Errorf("got %q", got)
		}
	})
}

// countingBody is an endless response body that records how much of it
// was read.
type countingBody struct {
	prefix io.Reader
	n      int64
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.prefix.Read(p)
	if err != nil {
		for i := range p {
			p[i] = ' '
		}
		n = len(p)
	}
	b.n += int64(n)
	return n, nil
}

func (b *countingBody) Close() error { return nil }

func TestOversizedResponse(t *testing.T) {
	pad := strings.Repeat(" ", maxResponseBytes)
	cut := "<net><handle>NET-CUT-SHORT"
	cases := map[string]struct {
		status     int
		body       string
		wantHandle string
		submitErr  error
		removeErr  error
	}{
		"handle before the cut":     {200, "<net><handle>NET-1</handle>", "NET-1", nil, nil},
		"handle after the cut":      {200, "<net>" + pad + "<handle>NET-1</handle></net>", "", ErrUnconfirmed, nil},
		"handle cut in half":        {200, "<net>" + pad[:maxResponseBytes+1-len(cut)] + cut[len("<net>"):] + "-1</handle></net>", "", ErrUnconfirmed, nil},
		"handle of another element": {200, "<net><org><handle>ORG-1</handle></org>", "", ErrUnconfirmed, nil},
		"handle after </net>":       {200, "<net></net><handle>NET-1</handle>", "", ErrUnconfirmed, nil},
		"invalid handle":            {200, "<net><handle>NET 1</handle>", "", ErrUnconfirmed, nil},
		"not a net":                 {200, "<ticketedRequest><handle>T-1</handle>", "", ErrUnconfirmed, nil},
		"server error":              {503, "down", "", ErrTransient, ErrTransient},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var body *countingBody
			c := NewClient(leakConfig("https://arin.invalid"), &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					body = &countingBody{prefix: strings.NewReader(tc.body)}
					return &http.Response{StatusCode: tc.status, Body: body, Request: r}, nil
				}),
			})
			res, err := c.SubmitReassignDetailed(t.Context(), sampleJob())
			if !errors.Is(err, tc.submitErr) {
				t.Errorf("submit: got %v, want %v", err, tc.submitErr)
			}
			if err != nil {
				assertStorable(t, err.Error())
			}
			if res.NetHandle != tc.wantHandle || res.RawXML != "" {
				t.Errorf("handle = %q, want %q; RawXML has %d bytes", res.NetHandle, tc.wantHandle, len(res.RawXML))
			}
			if body.n > maxResponseBytes+1 {
				t.Errorf("read %d bytes, cap is %d", body.n, maxResponseBytes)
			}
			if err := c.RemoveReassignment(t.Context(), "NET-PARENT", "NET-CHILD"); !errors.Is(err, tc.removeErr) {
				t.Errorf("remove: got %v, want %v", err, tc.removeErr)
			}
		})
	}
}

// The worker logs and stores the handle and the API returns it, so a
// success response must not be a way around the redaction.
func TestSubmit_InvalidNetHandle(t *testing.T) {
	const realKey = "API-1A2B-3C4D-5E6F-7G8H"
	for name, handle := range map[string]string{
		"api key":              realKey,
		"api key, other case":  strings.ToLower(realKey),
		"api key in handle":    "NET-" + realKey + "-1",
		"request query":        "apikey=" + realKey,
		"longer than column":   "NET-" + strings.Repeat("1", 61),
		"space inside":         "NET-1 NET-2",
		"line break inside":    "NET-1&#10;NET-2",
		"only dots":            "..",
		"leading hyphen":       "-NET-1",
		"not ascii":            "NET-\u0661",
		"longer than error":    strings.Repeat(realKey, 200),
		"markup in the handle": "&lt;b&gt;" + realKey,
	} {
		t.Run(name, func(t *testing.T) {
			client := NewClient(Config{Endpoint: "https://arin.invalid", APIKey: realKey, Enabled: true}, &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					body := "<net><handle>" + handle + "</handle></net>"
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
				}),
			})
			var logs bytes.Buffer
			w := &Worker{Log: slog.New(slog.NewTextHandler(&logs, nil))}
			job := sampleJob()
			job.AllocationID = uuid.New()
			q := &fakeJobQ{jobs: []dbq.ClaimNextArinSubmitJobRow{job}}
			if _, err := w.ProcessOne(t.Context(), q, client); err != nil {
				t.Fatal(err)
			}
			if len(q.registered) != 0 || len(q.failed) != 1 {
				t.Fatalf("registered %+v, failed %+v; want one failure", q.registered, q.failed)
			}
			// The whole message is pinned: the bad value must not be in it.
			const want = "arin outcome unknown: the net may be registered, check ARIN before retrying: arin http 200: response has an invalid net handle"
			if got := q.failed[0].Error; got != want {
				t.Errorf("stored error = %q, want %q", got, want)
			}
			if strings.Contains(strings.ToUpper(logs.String()), realKey) {
				t.Errorf("log contains the api key: %s", logs.String())
			}
		})
	}
}

func TestSubmit_ValidNetHandles(t *testing.T) {
	for in, want := range map[string]string{
		"NET-192-0-2-0-1":                "NET-192-0-2-0-1",
		"NET6-2001-DB8-1":                "NET6-2001-DB8-1",
		"net_1.a":                        "net_1.a",
		"\n  NET-1\n":                    "NET-1",
		"NET-" + strings.Repeat("1", 60): "NET-" + strings.Repeat("1", 60),
	} {
		c := NewClient(Config{APIKey: "API-1A2B-3C4D-5E6F-7G8H", Enabled: true}, nil)
		res, err := c.classifyResponse(200, []byte("<net><handle>"+in+"</handle></net>"))
		if err != nil || res.NetHandle != want {
			t.Errorf("handle %q: got %q, %v", in, res.NetHandle, err)
		}
	}
}
