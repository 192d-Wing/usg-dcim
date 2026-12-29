package nicreg

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/audit"
	"github.com/usg-dcim/packages/otter-go/internal/auth/authtest"
)

// Nobody approves a form they created or submitted. Rejecting it is allowed,
// as cancelling is.
func TestApprove_OwnForm(t *testing.T) {
	me, other := uuid.New(), uuid.New()
	const refused = `{"detail":"you made this request; another person must approve it"}`
	const unknown = `{"detail":"it is not known who submitted this form, so it cannot be approved; reject it and make it again"}`
	created := time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)
	at := func(d time.Duration) *time.Time { t := created.Add(d); return &t }
	for _, tc := range []struct {
		name                         string
		caller, requester, submitter uuid.UUID
		submitted                    *time.Time
		status, action               string
		want                         int
	}{
		{"created", me, me, uuid.Nil, at(0), "submitted", "approve", 403},
		{"created, submitted by another", me, me, other, at(time.Hour), "submitted", "approve", 403},
		{"submitted for another", me, other, me, at(time.Hour), "submitted", "approve", 403},
		{"own draft", me, me, uuid.Nil, nil, "draft", "approve", 403},
		{"another person's draft", me, other, uuid.Nil, nil, "draft", "approve", 409},
		{"another person's", me, other, other, at(time.Hour), "submitted", "approve", 200},
		{"no requester", me, uuid.Nil, uuid.Nil, at(0), "submitted", "approve", 200},
		{"no requester, no caller ID", uuid.Nil, uuid.Nil, uuid.Nil, at(0), "submitted", "approve", 200},
		{"at creation, no row", me, other, uuid.Nil, at(0), "submitted", "approve", 200},
		{"separately, no row", me, other, uuid.Nil, at(time.Hour), "submitted", "approve", 409},
		{"a moment later, no row", me, other, uuid.Nil, at(time.Microsecond), "submitted", "approve", 409},
		{"clock set back, no row", me, other, uuid.Nil, at(-time.Microsecond), "submitted", "approve", 409},
		{"no time, no row", me, other, uuid.Nil, nil, "submitted", "approve", 409},
		{"a moment later, row", me, other, other, at(time.Microsecond), "submitted", "approve", 200},
		{"own, no row", me, me, uuid.Nil, at(time.Hour), "submitted", "approve", 403},
		{"reject, no row", me, other, uuid.Nil, at(time.Hour), "submitted", "reject", 200},
		{"reject own", me, me, me, at(time.Hour), "submitted", "reject", 200},
	} {
		f := &fakeQ{submitter: tc.submitter, reg: dbq.NicRegistration{ID: uuid.New(), TemplateType: "network",
			RequesterUserID: tc.requester, Status: tc.status, CreatedAt: created, SubmittedAt: tc.submitted}}
		p := authtest.PrincipalWithCaps("*")
		p.Subject = tc.caller
		r := chi.NewRouter()
		(&Handler{Q: f}).Mount(r)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, authtest.Request("POST", "/nic-registrations/"+f.reg.ID.String()+"/"+tc.action, p, nil))
		if rec.Code != tc.want || tc.want == 403 && strings.TrimSpace(rec.Body.String()) != refused {
			t.Errorf("%s: %d %s, want %d", tc.name, rec.Code, rec.Body, tc.want)
		}
		if tc.want == 409 && tc.status == "submitted" && strings.TrimSpace(rec.Body.String()) != unknown {
			t.Errorf("%s: %s", tc.name, rec.Body)
		}
		if f.decided != (tc.want == 200) {
			t.Errorf("%s: written = %v", tc.name, f.decided)
		}
	}
}

// failingAudit refuses rows without any database error to abort a transaction.
type failingAudit struct{}

func (failingAudit) InsertAuditLog(context.Context, dbq.InsertAuditLogParams) error {
	return errors.New("refused")
}

// A submission that is not recorded has not succeeded.
func TestSubmit_ReportsAuditFailure(t *testing.T) {
	for name, rec := range map[string]audit.Recorder{"fails": failingAudit{}, "missing": nil} {
		f := &fakeQ{reg: dbq.NicRegistration{ID: uuid.New(), Status: "draft"}}
		r := chi.NewRouter()
		(&Handler{Q: f, Audit: rec}).Mount(r)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, authtest.Request("POST", "/nic-registrations/"+f.reg.ID.String()+"/submit", authtest.PrincipalWithCaps("*"), nil))
		if w.Code != 500 {
			t.Errorf("%s: %d %s, want 500", name, w.Code, w.Body)
		}
	}
}
