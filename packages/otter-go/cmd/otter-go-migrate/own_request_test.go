package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

// Nobody approves what they asked for, however they sign in. An unlimited
// administrator is no exception.
func TestOwnRequest_Live(t *testing.T) {
	const refused = `{"detail":"you made this request; another person must approve it"}`
	e := newScopeEnv(t)
	pool, star := e.lirPool(), e.newRole("*")
	person := func() (uuid.UUID, map[string]credential) {
		user, sub := e.newUser()
		e.grant(user, star)
		raw := "dcim_" + uuid.NewString()
		if _, err := e.q.CreateApiToken(context.Background(), dbq.CreateApiTokenParams{Name: "t", OwnerUserID: user,
			TokenHash: auth.HashAPIToken(raw), PermissionCodes: []byte(`["*"]`), ScopeJson: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
		return user, map[string]credential{"session": e.session(user), "console": e.console(sub),
			"API token": func() http.Header { return http.Header{"Authorization": {"Bearer " + raw}} }}
	}
	me, mine := person()
	other, others := person()
	submit := func(as credential) string {
		e.expect(t, as, "POST", "/lir/requests", fmt.Sprintf(
			`{"organization_id":%q,"pool_id":%q,"ip_family":4,"prefix_length":29,"justification":"x"}`, orgAcme, pool), 201)
		return "/lir/requests/" + e.text(`SELECT id::text FROM lir_requests ORDER BY created_at DESC LIMIT 1`)
	}
	form := func(requester uuid.UUID, status string) string {
		id := uuid.NewString()
		e.exec(`INSERT INTO nic_registrations (id, template_type, action_type, organization_id, requester_user_id, status, submitted_at)
		        VALUES ($1, 'network', 'N', $2, $3, $4::text, CASE WHEN $4::text = 'submitted' THEN NOW() END)`, id, orgAcme, requester, status)
		return "/nic-registrations/" + id
	}
	state := func() string {
		return e.text(`SELECT concat((SELECT string_agg(r::text, ';' ORDER BY id) FROM lir_requests r),
		                             (SELECT string_agg(a::text, ';' ORDER BY id) FROM lir_allocations a),
		                             (SELECT count(*) FROM supernets),
		                             (SELECT string_agg(n::text, ';' ORDER BY id) FROM nic_registrations n))`)
	}
	refuse := func(as credential, path string) {
		t.Helper()
		before := state()
		if got := strings.TrimSpace(e.expect(t, as, "POST", path+"/approve", "", 403)); got != refused {
			t.Errorf("POST %s/approve: %s", path, got)
		}
		if state() != before {
			t.Errorf("refused POST %s/approve changed something", path)
		}
	}

	// Made with any sign-in, refused with every other.
	for made, maker := range mine {
		request := submit(maker)
		draft := form(other, "draft")
		e.expect(t, maker, "POST", draft+"/submit", "", 200)
		for with, cred := range mine {
			t.Run("made by "+made+", approved by "+with, func(t *testing.T) {
				refuse(cred, request)
				refuse(cred, draft) // created by the other, submitted by me
				refuse(cred, form(me, "submitted"))
				refuse(cred, form(me, "draft"))
			})
		}
		e.expect(t, others["session"], "POST", request+"/approve", "", 200)
		// The other person created that form, so a third one decides.
		refuse(others["session"], draft)
		_, third := person()
		e.expect(t, third["console"], "POST", draft+"/approve", "", 200)
	}
	e.expect(t, others["API token"], "POST", form(me, "submitted")+"/approve", "", 200)
	e.expect(t, others["session"], "POST", form(me, "draft")+"/approve", "", 409)

	// Rejecting one's own is allowed.
	e.expect(t, mine["session"], "POST", submit(mine["session"])+"/reject", `{"reason":"x"}`, 200)
	e.expect(t, mine["session"], "POST", form(me, "submitted")+"/reject", "", 200)

	// Someone who left does not block the decision. Their row stays: requests refer to it.
	gone, was := person()
	request, left := submit(was["session"]), form(gone, "submitted")
	if _, err := e.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, gone); err == nil {
		t.Error("a user with requests could be deleted; approval must then handle a missing requester")
	}
	e.exec(`UPDATE users SET is_active = FALSE WHERE id = $1`, gone)
	e.expect(t, mine["session"], "POST", request+"/approve", "", 200)
	e.expect(t, mine["session"], "POST", left+"/approve", "", 200)
}

// Who submitted a form is known only from the audit log, so a form is not
// submitted when that row cannot be written.
func TestSubmitForm_NeedsAuditRow_Live(t *testing.T) {
	e := newScopeEnv(t)
	user, _ := e.newUser()
	e.grant(user, e.newRole("*"))
	id := uuid.NewString()
	e.exec(`INSERT INTO nic_registrations (id, template_type, action_type, organization_id, requester_user_id, status)
	        VALUES ($1, 'network', 'N', $2, $3, 'draft')`, id, orgAcme, user)
	e.exec(`ALTER TABLE audit_log ADD CONSTRAINT test_refuse CHECK (action <> 'nicreg.submit')`)
	if rec := e.call(e.session(user), "POST", "/nic-registrations/"+id+"/submit", ""); rec.Code < 500 {
		t.Errorf("submit without an audit row = %d %s", rec.Code, rec.Body)
	}
	if got := e.text(`SELECT status FROM nic_registrations WHERE id = $1`, id); got != "draft" {
		t.Errorf("status = %s, want draft", got)
	}
	e.exec(`ALTER TABLE audit_log DROP CONSTRAINT test_refuse`)
	e.expect(t, e.session(user), "POST", "/nic-registrations/"+id+"/submit", "", 200)
	if got := e.text(`SELECT count(*)::text FROM audit_log WHERE action = 'nicreg.submit' AND target_id = $1 AND actor_user_id = $2`, id, user); got != "1" {
		t.Errorf("%s audit rows, want 1", got)
	}
}

// A form that was submitted separately and has no audit row about it can only
// be rejected and made again.
func TestUnknownSubmitter_Live(t *testing.T) {
	const unknown = `{"detail":"it is not known who submitted this form, so it cannot be approved; reject it and make it again"}`
	e := newScopeEnv(t)
	star := e.newRole("*")
	person := func() credential {
		user, _ := e.newUser()
		e.grant(user, star)
		return e.session(user)
	}
	asks, submits, decides := person(), person(), person()
	create := func(status string) string {
		var made struct {
			Registration dbq.NicRegistration `json:"registration"`
		}
		body := e.expect(t, asks, "POST", "/nic-registrations", fmt.Sprintf(`{"template_type":"dnskey","action_type":"N","organization_id":%q,"status":%q,
			"payload":{"domain_handle":"x.example.test","start_date":"2027-01-01","end_date":"2027-06-01","ksk_value":"k"}}`, orgAcme, status), 201)
		if err := json.Unmarshal([]byte(body), &made); err != nil {
			t.Fatal(err)
		}
		return made.Registration.ID.String()
	}
	path := func(id, action string) string { return "/nic-registrations/" + id + "/" + action }
	refused := func(id string) {
		t.Helper()
		for _, cred := range []credential{submits, decides} {
			if got := strings.TrimSpace(e.expect(t, cred, "POST", path(id, "approve"), "", 409)); got != unknown {
				t.Errorf("approve: %s", got)
			}
		}
		if got := e.text(`SELECT status FROM nic_registrations WHERE id = $1`, id); got != "submitted" {
			t.Errorf("status = %s", got)
		}
	}
	// withoutRow is what a version that only logged a failed audit row left.
	withoutRow := func(submittedAt string) string {
		id := create("draft")
		e.exec(`UPDATE nic_registrations SET status = 'submitted', submitted_at = `+submittedAt+` WHERE id = $1`, id)
		return id
	}

	// Submitted at creation: no submit row, and none needed.
	e.expect(t, decides, "POST", path(create("submitted"), "approve"), "", 200)
	// Submitted separately, with its row.
	id := create("draft")
	e.expect(t, submits, "POST", path(id, "submit"), "", 200)
	e.expect(t, decides, "POST", path(id, "approve"), "", 200)
	// A row that names nobody does not help.
	id = withoutRow(`NOW()`)
	e.exec(`INSERT INTO audit_log (id, occurred_at, action, target_type, target_id, success, diff_json, metadata_json, created_at, updated_at)
	        VALUES (gen_random_uuid(), NOW(), 'nicreg.submit', 'nic_registration', $1, TRUE, '{}', '{}', NOW(), NOW())`, id)
	refused(id)

	for name, at := range map[string]string{"later": `NOW()`, "a microsecond later": `created_at + INTERVAL '1 microsecond'`,
		"clock set back": `created_at - INTERVAL '1 microsecond'`, "no time": `NULL`} {
		t.Run(name, func(t *testing.T) {
			id := withoutRow(at)
			refused(id)
			e.expect(t, asks, "POST", path(id, "approve"), "", 403)
			// The way out that the answer names.
			e.expect(t, decides, "POST", path(id, "reject"), `{"notes":"submitter unknown"}`, 200)
			e.expect(t, decides, "POST", path(create("submitted"), "approve"), "", 200)
		})
	}
}
