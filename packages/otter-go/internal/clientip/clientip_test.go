package clientip

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// from runs a request through the middleware for value.
func from(t *testing.T, value, peer string, header http.Header) string {
	t.Helper()
	mw, err := New(value)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = peer
	for k, v := range header {
		r.Header[k] = v
	}
	var got string
	mw(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = From(r)
		if r.RemoteAddr != peer {
			t.Errorf("RemoteAddr changed to %q", r.RemoteAddr)
		}
	})).ServeHTTP(httptest.NewRecorder(), r)
	return got
}

func TestFrom(t *testing.T) {
	const peer = "10.0.0.9:4444"
	const list = "10.0.0.0/8, 2001:db8:aa::/48"
	for _, tc := range []struct {
		name, value, peer string
		xff               []string
		want              string
	}{
		{"default: what the nearest proxy saw", "", peer, []string{"198.51.100.7"}, "198.51.100.7"},
		{"default: added entries do not count", "", peer, []string{"203.0.113.1, 198.51.100.7"}, "198.51.100.7"},
		{"default: last of several lines", "", peer, []string{"203.0.113.1", "203.0.113.2, 198.51.100.7"}, "198.51.100.7"},
		{"default: no header", "", peer, nil, "10.0.0.9"},
		{"default: last entry is not an address", "", peer, []string{"203.0.113.1, unknown"}, "10.0.0.9"},
		{"default: IPv6", "", peer, []string{"2001:DB8::1"}, "2001:db8::1"},
		{"default: mapped IPv4", "", peer, []string{"::ffff:198.51.100.7"}, "198.51.100.7"},
		{"default: blank value", "  ", peer, []string{"198.51.100.7"}, "198.51.100.7"},

		{"list: one proxy", list, peer, []string{"198.51.100.7"}, "198.51.100.7"},
		{"list: several proxies", list, peer, []string{"203.0.113.1, 198.51.100.7, 10.1.1.1, 2001:db8:aa::5"}, "198.51.100.7"},
		{"list: several lines", list, peer, []string{"203.0.113.1, 198.51.100.7", "10.1.1.1"}, "198.51.100.7"},
		{"list: peer is not a proxy", list, "198.51.100.8:1", []string{"203.0.113.1"}, "198.51.100.8"},
		{"list: mapped peer and entry", list, "[::ffff:10.0.0.9]:1", []string{"198.51.100.7, ::ffff:10.1.1.1"}, "198.51.100.7"},
		{"list: only proxies", list, peer, []string{"10.1.1.1, 10.2.2.2"}, "10.0.0.9"},
		{"list: garbage before a client is found", list, peer, []string{"203.0.113.1, unknown, 10.1.1.1"}, "10.0.0.9"},
		{"list: a listed client is skipped too", list, peer, []string{"203.0.113.1, 10.1.1.1"}, "203.0.113.1"},
		{"list: no header", list, peer, nil, "10.0.0.9"},

		{"none", "none", peer, []string{"198.51.100.7"}, "10.0.0.9"},
		{"none: mapped IPv4", "none", "[::ffff:198.51.100.7]:1", nil, "198.51.100.7"},
		{"none: IPv6", "none", "[2001:db8::1]:1", []string{"198.51.100.7"}, "2001:db8::1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Headers that must never count, in any mode.
			header := http.Header{"True-Client-Ip": {"192.0.2.66"}, "X-Real-Ip": {"192.0.2.66"}, "Forwarded": {"for=192.0.2.66"}}
			if tc.xff != nil {
				header["X-Forwarded-For"] = tc.xff
			}
			if got := from(t, tc.value, tc.peer, header); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// Without the middleware the peer is used.
func TestFrom_NoMiddleware(t *testing.T) {
	for peer, want := range map[string]string{
		"192.0.2.1:1000": "192.0.2.1", "[::ffff:192.0.2.1]:1": "192.0.2.1", "[2001:db8::1]:1": "2001:db8::1", "192.0.2.1": "192.0.2.1", "pipe": "pipe",
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = peer
		r.Header.Set("X-Forwarded-For", "203.0.113.1")
		if got := From(r); got != want {
			t.Errorf("%s: %q, want %q", peer, got, want)
		}
	}
}

func TestFromEnv(t *testing.T) {
	for _, value := range []string{"nonsense", "10.0.0.1", "10.0.0.0/33", "10.0.0.0/8,", "10.0.0.0/8,none", "None", "10.0.0.0/8 10.1.0.0/16", "::ffff:10.0.0.0/104"} {
		t.Setenv(envTrustedProxies, value)
		var logs bytes.Buffer
		if mw, err := FromEnv(slog.New(slog.NewJSONHandler(&logs, nil))); err == nil || mw != nil {
			t.Errorf("%q accepted", value)
		}
		if !strings.Contains(logs.String(), `"level":"ERROR","msg":"trusted_proxies_invalid"`) {
			t.Errorf("%q: logs %s", value, &logs)
		}
	}
	for value, want := range map[string]string{
		"":                     "last X-Forwarded-For address",
		"none":                 "TCP peer",
		"10.0.0.0/8, fd00::/8": "not a trusted proxy",
		" 10.244.0.0/16 ":      "not a trusted proxy",
	} {
		t.Setenv(envTrustedProxies, value)
		var logs bytes.Buffer
		if _, err := FromEnv(slog.New(slog.NewJSONHandler(&logs, nil))); err != nil {
			t.Errorf("%q: %v", value, err)
		}
		if got := logs.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, want) {
			t.Errorf("%q: logs %s, want one line with %q", value, got, want)
		}
	}
}
