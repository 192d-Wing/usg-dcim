package lir

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// The bodies of cancel, approve and return-confirm may be left out. What
// is sent must count, with or without a length.
func TestOptionalBodies(t *testing.T) {
	type scenario struct {
		path  string
		notes func() string // as stored or audited
	}
	scenarios := map[string]func(*testing.T) (*fakeQ, scenario){
		"cancel": func(t *testing.T) (*fakeQ, scenario) {
			f, request, _ := setupApproveScenario(t)
			return f, scenario{"/lir/requests/" + request.String() + "/cancel", func() string { return deref(f.requests[request].DecisionNotes) }}
		},
		"approve": func(t *testing.T) (*fakeQ, scenario) {
			f, request, _ := setupApproveScenario(t)
			return f, scenario{"/lir/requests/" + request.String() + "/approve", func() string { return deref(f.approveCalled.DecisionNotes) }}
		},
		"return-confirm": func(t *testing.T) (*fakeQ, scenario) {
			f, allocation, _ := setupReturnScenario(t, "return_requested", "none")
			return f, scenario{"/lir/allocations/" + allocation.String() + "/return-confirm", func() string {
				if strings.Contains(string(f.audit[0].MetadataJson), `"notes":"keep"`) {
					return "keep"
				}
				return ""
			}}
		},
	}
	for name, setup := range scenarios {
		for _, tc := range []struct {
			name    string
			body    string
			chunked bool
			code    int
			notes   string
		}{
			{"none", "", false, 200, ""},
			{"sized", `{"notes":"keep"}`, false, 200, "keep"},
			{"chunked", `{"notes":"keep"}`, true, 200, "keep"},
			{"empty chunked", "", true, 200, ""},
			{"malformed", "{", false, 400, ""},
			{"malformed chunked", "{", true, 400, ""},
			{"only spaces", "  ", true, 400, ""},
		} {
			t.Run(name+", "+tc.name, func(t *testing.T) {
				f, s := setup(t)
				srv := httptest.NewServer(mount(f))
				defer srv.Close()
				var body io.Reader = strings.NewReader(tc.body)
				if tc.chunked {
					body = struct{ io.Reader }{body} // hides the length
				}
				resp, err := http.Post(srv.URL+s.path, "application/json", body)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				got, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != tc.code {
					t.Fatalf("%d %s, want %d", resp.StatusCode, got, tc.code)
				}
				if tc.code != 200 {
					if strings.TrimSpace(string(got)) != `{"detail":"bad request body"}` || len(f.audit) != 0 {
						t.Errorf("%s, %d audit rows", got, len(f.audit))
					}
					return
				}
				if n := s.notes(); n != tc.notes {
					t.Errorf("notes = %q, want %q", n, tc.notes)
				}
			})
		}
	}
}

// A pool named in a chunked body is the pool the block comes from.
func TestApprove_ChunkedPoolOverride(t *testing.T) {
	f, request, _ := setupApproveScenario(t)
	other := uuid.New() // does not exist, so using it is a 404
	req := httptest.NewRequest("POST", "/lir/requests/"+request.String()+"/approve",
		struct{ io.Reader }{strings.NewReader(`{"approved_pool_id":"` + other.String() + `"}`)})
	rec := httptest.NewRecorder()
	mount(f).ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || f.approveCalled != nil {
		t.Errorf("%d %s, want 404 for the named pool", rec.Code, rec.Body)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
