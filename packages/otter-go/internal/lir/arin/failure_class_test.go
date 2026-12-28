// Tests for which failures are retried and which hold the row, over
// both directions and from the HTTP exchange to MarkArinFailed.
package arin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
)

func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// dropConn reads the whole request, then closes without a response.
func dropConn(_ http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	panic(http.ErrAbortHandler)
}

// hang reads the whole request and answers only once the client is gone.
func hang(_ http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	<-r.Context().Done()
}

func TestFailureClasses(t *testing.T) {
	const (
		ok          = "" // success, no failure recorded
		transient   = "transient"
		config      = "config"
		permanent   = "permanent"
		unconfirmed = "unconfirmed"
	)
	type setup struct {
		handler http.HandlerFunc // served over plain HTTP unless h2 is set
		h2      bool
		cfg     func(*Config)
		client  *http.Client
		submit  func(*dbq.ClaimNextArinSubmitJobRow)
		remove  func(*dbq.ClaimNextArinRemoveJobRow)
		cancel  time.Duration // cancels the worker's context after this; <0 = before the call
	}
	dialError := func(err error) *http.Client {
		return &http.Client{Transport: &http.Transport{
			DialContext: func(context.Context, string, string) (net.Conn, error) { return nil, err },
		}}
	}
	cases := map[string]struct {
		setup
		wantSubmit, wantRemove string
	}{
		// Clearly not sent.
		"dns":            {setup{client: dialError(&net.DNSError{Err: "no such host", Name: "arin.invalid"})}, transient, transient},
		"connect":        {setup{client: dialError(errors.New("connection refused"))}, transient, transient},
		"tls":            {setup{handler: reply(200, ""), h2: true, client: &http.Client{}}, transient, transient},
		"stopped before": {setup{handler: reply(200, ""), cancel: -1}, transient, transient},

		// Sent, outcome unknown.
		"dropped connection":    {setup{handler: dropConn}, unconfirmed, transient},
		"dropped http2 stream":  {setup{handler: dropConn, h2: true}, unconfirmed, transient},
		"timeout":               {setup{handler: hang, cfg: func(c *Config) { c.Timeout = 250 * time.Millisecond }}, unconfirmed, transient},
		"worker stopped during": {setup{handler: hang, cancel: 250 * time.Millisecond}, unconfirmed, transient},
		"malformed response": {setup{handler: func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				panic(err)
			}
			_, _ = io.WriteString(conn, "nonsense\r\n\r\n")
			_ = conn.Close()
		}}, unconfirmed, transient},

		// 2xx without a usable handle. A removal needs only the status.
		"2xx empty":          {setup{handler: reply(200, "")}, unconfirmed, ok},
		"2xx ticket":         {setup{handler: reply(200, "<ticketedRequest/>")}, unconfirmed, ok},
		"2xx no handle":      {setup{handler: reply(201, "<net></net>")}, unconfirmed, ok},
		"2xx invalid handle": {setup{handler: reply(200, "<net><handle>..</handle></net>")}, unconfirmed, ok},
		"2xx oversized":      {setup{handler: reply(200, "<net>"+strings.Repeat(" ", maxResponseBytes)+"</net>")}, unconfirmed, ok},
		"2xx cut off": {setup{handler: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "500")
			_, _ = io.WriteString(w, "<net><startAddress>192.0.2.0")
		}}, unconfirmed, ok},

		// Rejections of this one request.
		"400":              {setup{handler: reply(400, "bad")}, permanent, permanent},
		"404":              {setup{handler: reply(404, "no such net")}, permanent, ok},
		"409":              {setup{handler: reply(409, "overlap")}, permanent, permanent},
		"422":              {setup{handler: reply(422, "bad")}, permanent, permanent},
		"bad prefix":       {setup{handler: reply(200, ""), submit: func(j *dbq.ClaimNextArinSubmitJobRow) { j.Prefix = "x" }}, permanent, ok},
		"empty net handle": {setup{handler: reply(200, "<net><handle>NET-1</handle></net>"), remove: func(j *dbq.ClaimNextArinRemoveJobRow) { j.NetHandle = " " }}, ok, permanent},

		// Would hit every row, or clears by itself.
		"301": {setup{handler: reply(301, "")}, config, config},
		"302 with bad location": {setup{handler: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "http://bad host/")
			w.WriteHeader(302)
		}}, config, config},
		"308":              {setup{handler: reply(308, "")}, config, config},
		"401":              {setup{handler: reply(401, "bad key")}, config, config},
		"403":              {setup{handler: reply(403, "denied")}, config, config},
		"disabled":         {setup{cfg: func(c *Config) { c.Enabled = false }}, config, config},
		"missing key":      {setup{cfg: func(c *Config) { c.APIKey = " " }}, config, config},
		"malformed url":    {setup{cfg: func(c *Config) { c.Endpoint = "http://bad host" }}, config, config},
		"endpoint scheme":  {setup{cfg: func(c *Config) { c.Endpoint = "ftp://arin.invalid" }}, config, config},
		"endpoint no host": {setup{cfg: func(c *Config) { c.Endpoint = "https:///regrws" }}, config, config},
		"408":              {setup{handler: reply(408, "")}, transient, transient},
		"429":              {setup{handler: reply(429, "slow down")}, transient, transient},
		"500":              {setup{handler: reply(500, "")}, transient, transient},
		"502":              {setup{handler: reply(502, "")}, transient, transient},
		"503":              {setup{handler: reply(503, "")}, transient, transient},
		"504":              {setup{handler: reply(504, "")}, transient, transient},
	}
	const prevAttempts = 1

	for name, tc := range cases {
		run := func(want string, process func(context.Context, *Worker, *Client) []dbq.MarkArinFailedParams) func(*testing.T) {
			return func(t *testing.T) {
				cfg := Config{Endpoint: "https://arin.invalid", APIKey: "API-1A2B-3C4D-5E6F-7G8H", Enabled: true, Timeout: 5 * time.Second}
				httpClient := tc.client
				if tc.handler != nil {
					srv := httptest.NewUnstartedServer(tc.handler)
					srv.Config.ErrorLog = log.New(io.Discard, "", 0)
					if tc.h2 {
						srv.EnableHTTP2 = true
						srv.StartTLS()
						if httpClient == nil {
							httpClient = srv.Client()
						}
					} else {
						srv.Start()
					}
					defer srv.Close()
					cfg.Endpoint = srv.URL
				}
				if tc.cfg != nil {
					tc.cfg(&cfg)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.cancel < 0 {
					cancel()
				} else if tc.cancel > 0 {
					time.AfterFunc(tc.cancel, cancel)
				}
				var logs bytes.Buffer
				w := &Worker{Log: slog.New(slog.NewTextHandler(&logs, nil))}
				failed := process(ctx, w, NewClient(cfg, httpClient))

				if want == ok {
					if len(failed) != 0 {
						t.Fatalf("got failure %+v, want success", failed)
					}
					return
				}
				if len(failed) != 1 {
					t.Fatalf("got %d recorded failures, want 1; log: %s", len(failed), logs.String())
				}
				hold := want == permanent || want == unconfirmed
				var wantMin int32
				if hold {
					wantMin = MaxAttempts
				}
				if failed[0].MinAttempts != wantMin {
					t.Errorf("MinAttempts = %d, want %d (%s)", failed[0].MinAttempts, wantMin, failed[0].Error)
				}
				advice := "the net may be registered, check ARIN before retrying"
				if got := strings.Contains(failed[0].Error, advice); got != (want == unconfirmed) {
					t.Errorf("error advises checking ARIN = %v: %s", got, failed[0].Error)
				}
				// The log keeps the true attempt number of a held row.
				for _, part := range []string{fmt.Sprintf("attempt=%d ", prevAttempts+1), "class=" + want + " ", fmt.Sprintf("held=%v ", hold)} {
					if !strings.Contains(logs.String(), part) {
						t.Errorf("log lacks %q: %s", part, logs.String())
					}
				}
			}
		}
		t.Run(name+"/submit", run(tc.wantSubmit, func(ctx context.Context, w *Worker, c *Client) []dbq.MarkArinFailedParams {
			job := sampleJob()
			job.AllocationID, job.ArinAttempts = uuid.New(), prevAttempts
			if tc.submit != nil {
				tc.submit(&job)
			}
			q := &fakeJobQ{jobs: []dbq.ClaimNextArinSubmitJobRow{job}}
			if _, err := w.ProcessOne(ctx, q, c); err != nil {
				t.Error(err)
			}
			return q.failed
		}))
		t.Run(name+"/remove", run(tc.wantRemove, func(ctx context.Context, w *Worker, c *Client) []dbq.MarkArinFailedParams {
			job := dbq.ClaimNextArinRemoveJobRow{AllocationID: uuid.New(), NetHandle: "NET-1", ParentNetHandle: "NET-P", ArinAttempts: prevAttempts}
			if tc.remove != nil {
				tc.remove(&job)
			}
			q := &fakeRemoveJobQ{jobs: []dbq.ClaimNextArinRemoveJobRow{job}}
			if _, err := w.ProcessOneRemove(ctx, q, c); err != nil {
				t.Error(err)
			}
			return q.failed
		}))
	}
}

// An error nobody classified must not be retried by accident.
func TestFailureClass_UnclassifiedIsHeld(t *testing.T) {
	if class, hold := failureClass(errors.New("surprise")); class != "unclassified" || !hold {
		t.Errorf("got %s, hold=%v", class, hold)
	}
}
