package nicreg

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

// fakeQ holds one registration and records the decision on it.
type fakeQ struct {
	Querier
	reg     dbq.NicRegistration
	decided bool
	notes   *string
	push    *bool

	submitter uuid.UUID // who submitted the draft of someone else
}

func (f *fakeQ) GetNicRegistration(_ context.Context, id uuid.UUID) (dbq.NicRegistration, error) {
	if id != f.reg.ID {
		return dbq.NicRegistration{}, pgx.ErrNoRows
	}
	return f.reg, nil
}
func (f *fakeQ) SubmitNicRegistration(context.Context, uuid.UUID) (dbq.NicRegistration, error) {
	return f.reg, nil
}
func (f *fakeQ) GetNicRegistrationSubmitter(_ context.Context, a dbq.GetNicRegistrationSubmitterParams) (dbq.GetNicRegistrationSubmitterRow, error) {
	known := a.ID == f.reg.ID && f.submitter != uuid.Nil
	return dbq.GetNicRegistrationSubmitterRow{Known: known, IsUser: known && a.UserID == f.submitter}, nil
}
func (f *fakeQ) CancelNicRegistration(_ context.Context, a dbq.CancelNicRegistrationParams) (dbq.NicRegistration, error) {
	f.decided, f.notes = true, a.Notes
	return f.reg, nil
}
func (f *fakeQ) ApproveNicRegistration(_ context.Context, a dbq.ApproveNicRegistrationParams) (dbq.NicRegistration, error) {
	f.decided, f.notes, f.push = true, a.Notes, a.PushToArin
	return f.reg, nil
}
func (f *fakeQ) RejectNicRegistration(_ context.Context, a dbq.RejectNicRegistrationParams) (dbq.NicRegistration, error) {
	f.decided, f.notes = true, a.Notes
	return f.reg, nil
}

// The bodies of cancel, approve and reject may be left out. What is sent
// must count, with or without a length.
func TestOptionalBodies(t *testing.T) {
	org, other := uuid.New(), uuid.New()
	send := func(f *fakeQ, limitedTo uuid.UUID, action, body string, chunked bool) (int, string) {
		t.Helper()
		p := auth.Principal{Capabilities: []string{"nicreg:requests:*"}}
		if limitedTo != uuid.Nil {
			scope := auth.Scope{OrganizationIDs: map[uuid.UUID]struct{}{limitedTo: {}}}
			p.Scopes = map[string]auth.Scope{capCancel: scope, capApprove: scope, capReject: scope}
		}
		r := chi.NewRouter()
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
			})
		})
		(&Handler{Q: f}).Mount(r)
		srv := httptest.NewServer(r)
		defer srv.Close()
		var b io.Reader = strings.NewReader(body)
		if chunked {
			b = struct{ io.Reader }{b} // hides the length
		}
		resp, err := http.Post(srv.URL+"/nic-registrations/"+f.reg.ID.String()+"/"+action, "application/json", b)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		got, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(got))
	}
	newFake := func() *fakeQ {
		return &fakeQ{reg: dbq.NicRegistration{ID: uuid.New(), OrganizationID: org, TemplateType: "network", Status: "submitted", SubmittedAt: &time.Time{}}}
	}
	for _, action := range []string{"cancel", "approve", "reject"} {
		for _, tc := range []struct {
			name, body string
			chunked    bool
			code       int
			notes      string
		}{
			{"none", "", false, 200, ""},
			{"sized", `{"notes":"keep","push_to_arin":true}`, false, 200, "keep"},
			{"chunked", `{"notes":"keep","push_to_arin":true}`, true, 200, "keep"},
			{"empty chunked", "", true, 200, ""},
			{"malformed", "{", false, 400, ""},
			{"malformed chunked", "{", true, 400, ""},
		} {
			f := newFake()
			code, got := send(f, uuid.Nil, action, tc.body, tc.chunked)
			if code != tc.code || f.decided != (tc.code == 200) {
				t.Errorf("%s, %s: %d %s, decided %v", action, tc.name, code, got, f.decided)
				continue
			}
			if tc.code == 400 && got != `{"detail":"bad request body"}` {
				t.Errorf("%s, %s: %s", action, tc.name, got)
			}
			if (f.notes == nil) != (tc.notes == "") || (f.notes != nil && *f.notes != tc.notes) {
				t.Errorf("%s, %s: notes %v, want %q", action, tc.name, f.notes, tc.notes)
			}
			if want := action == "approve" && tc.notes != ""; (f.push != nil && *f.push) != want {
				t.Errorf("%s, %s: push_to_arin %v, want %v", action, tc.name, f.push, want)
			}
		}
		// Only NIC staff decide, so a limit refuses approve and reject even
		// for one's own organization.
		foreign, own := 403, 403
		if action == "cancel" {
			foreign, own = 404, 200
		}
		for limitedTo, want := range map[uuid.UUID]int{other: foreign, org: own} {
			f := newFake()
			if code, got := send(f, limitedTo, action, `{"notes":"x"}`, true); code != want || f.decided != (want == 200) {
				t.Errorf("%s, limited, own %v: %d %s, decided %v; want %d", action, limitedTo == org, code, got, f.decided, want)
			}
		}
	}

	// A narrower role beside an unlimited one takes nothing away.
	for _, action := range []string{"approve", "reject"} {
		f := newFake()
		narrow := auth.Scope{OrganizationIDs: map[uuid.UUID]struct{}{other: {}}}
		p := auth.Principal{Capabilities: []string{"*", capApprove, capReject},
			Scopes: map[string]auth.Scope{"*": auth.GlobalScope(), capApprove: narrow, capReject: narrow}}
		r := chi.NewRouter()
		(&Handler{Q: f}).Mount(r)
		req := httptest.NewRequest("POST", "/nic-registrations/"+f.reg.ID.String()+"/"+action, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req.WithContext(auth.WithPrincipal(req.Context(), p)))
		if rec.Code != 200 || !f.decided {
			t.Errorf("%s, unlimited with a narrower role: %d %s", action, rec.Code, rec.Body)
		}
	}

	// A chunked push_to_arin is checked like any other.
	f := newFake()
	f.reg.TemplateType = "domain"
	if code, got := send(f, uuid.Nil, "approve", `{"push_to_arin":true}`, true); code != 422 || f.decided {
		t.Errorf("push_to_arin for a domain: %d %s", code, got)
	}
}
