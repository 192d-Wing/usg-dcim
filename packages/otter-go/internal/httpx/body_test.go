package httpx

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type unsized struct{ io.Reader }

// readCounter counts what is read from an endless body.
type readCounter struct{ n int }

func (c *readCounter) Read(p []byte) (int, error) { c.n += len(p); return len(p), nil }

func TestLimitBody(t *testing.T) {
	var got int
	h := LimitBody(func(r *http.Request) int64 {
		if r.URL.Path == "/bulk" {
			return 16 * MiB
		}
		return MiB
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = len(b)
	}))
	for _, tc := range []struct {
		name, path string
		size       int
		chunked    bool
		body       string // of the answer; "" when accepted
	}{
		{"empty", "/", 0, false, ""},
		{"empty chunked", "/", 0, true, ""},
		{"at the limit", "/", MiB, false, ""},
		{"at the limit, chunked", "/", MiB, true, ""},
		{"over", "/", MiB + 1, false, `{"detail":"request body is larger than 1 MiB"}`},
		{"over, chunked", "/", MiB + 1, true, `{"detail":"request body is larger than 1 MiB"}`},
		{"bulk, at the limit", "/bulk", 16 * MiB, true, ""},
		{"bulk, over", "/bulk", 16*MiB + 1, false, `{"detail":"request body is larger than 16 MiB"}`},
		{"bulk, over, chunked", "/bulk", 16*MiB + 1, true, `{"detail":"request body is larger than 16 MiB"}`},
	} {
		var body io.Reader = strings.NewReader(strings.Repeat("a", tc.size))
		if tc.chunked {
			body = unsized{body}
		}
		got = -1
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", tc.path, body))
		if tc.body == "" {
			if rec.Code != 200 || got != tc.size {
				t.Errorf("%s: %d, handler read %d of %d", tc.name, rec.Code, got, tc.size)
			}
		} else if rec.Code != 413 || strings.TrimSpace(rec.Body.String()) != tc.body || got != -1 {
			t.Errorf("%s: %d %s, handler read %d", tc.name, rec.Code, rec.Body, got)
		}
	}

	// A length over the limit is refused without reading; without a
	// length, reading stops at the limit.
	for name, length := range map[string]int64{"sized": MiB + 1, "chunked": -1} {
		c := &readCounter{}
		req := httptest.NewRequest("POST", "/", c)
		req.ContentLength = length
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 413 || (length > 0 && c.n != 0) || c.n > 3*MiB {
			t.Errorf("%s: %d after reading %d bytes", name, rec.Code, c.n)
		}
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/", io.MultiReader(strings.NewReader("{"), failing{})))
	if rec.Code != 400 || strings.TrimSpace(rec.Body.String()) != `{"detail":"bad request body"}` {
		t.Errorf("broken body: %d %s", rec.Code, rec.Body)
	}
}

type failing struct{}

func (failing) Read([]byte) (int, error) { return 0, errors.New("connection lost") }

func TestDecodeOptionalJSON(t *testing.T) {
	for _, tc := range []struct {
		name string
		body io.Reader
		ok   bool
		want string
	}{
		{"none", nil, true, ""},
		{"empty", strings.NewReader(""), true, ""},
		{"empty chunked", unsized{strings.NewReader("")}, true, ""},
		{"sized", strings.NewReader(`{"name":"x"}`), true, "x"},
		{"chunked", unsized{strings.NewReader(`{"name":"x"}`)}, true, "x"},
		{"malformed", strings.NewReader("{"), false, ""},
		{"malformed chunked", unsized{strings.NewReader("{")}, false, ""},
		{"wrong type", strings.NewReader(`{"name":1}`), false, ""},
		{"only spaces", strings.NewReader("  "), false, ""},
		{"connection lost", failing{}, false, ""},
	} {
		req, err := http.NewRequest("POST", "/", tc.body)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		var dst decodeTarget
		if ok := DecodeOptionalJSON(rec, req, &dst); ok != tc.ok || dst.Name != tc.want {
			t.Errorf("%s: ok %v, name %q", tc.name, ok, dst.Name)
		}
		if !tc.ok && (rec.Code != 400 || strings.TrimSpace(rec.Body.String()) != `{"detail":"bad request body"}`) {
			t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
		if tc.ok && rec.Body.Len() != 0 {
			t.Errorf("%s: wrote %s", tc.name, rec.Body)
		}
	}
}
