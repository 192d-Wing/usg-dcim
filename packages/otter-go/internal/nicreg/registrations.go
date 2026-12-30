// NIC registration lifecycle handlers — create, list, get, submit, cancel,
// approve, reject. Mirrors the org-scoped authorization model of internal/lir:
//   - create:  nicreg:requests:create; chosen organization_id must be in the
//     principal's scope when non-global.
//   - list/get: nicreg:requests:read; non-global scope filters to its orgs.
//   - submit:  nicreg:requests:update (draft -> submitted).
//   - cancel:  nicreg:requests:cancel (draft|submitted -> cancelled).
//   - approve: nicreg:requests:approve, unlimited (submitted -> approved), by
//     someone who neither created nor submitted the form; records the
//     push_to_arin upstream-routing decision.
//   - reject:  nicreg:requests:reject, unlimited (submitted -> rejected).
package nicreg

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/audit"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
)

// registrationResponse bundles the lifecycle header with its typed detail row.
type registrationResponse struct {
	Registration dbq.NicRegistration `json:"registration"`
	Detail       any                 `json:"detail"`
}

// ---- create ----

type createReq struct {
	TemplateType   string         `json:"template_type"`
	ActionType     string         `json:"action_type"`
	OrganizationID string         `json:"organization_id"`
	Status         string         `json:"status"` // "draft" | "submitted" (default)
	Payload        map[string]any `json:"payload"`
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.From(r.Context())
	if !ok {
		httpx.Error(w, http.StatusUnauthorized, "missing principal")
		return
	}
	var req createReq
	if !decodeBody(w, r, &req) {
		return
	}
	ts, known := Template(req.TemplateType)
	if !known {
		httpx.Error(w, http.StatusUnprocessableEntity, "unknown template_type: "+req.TemplateType)
		return
	}
	if !ts.ActionAllowed(req.ActionType) {
		httpx.Error(w, http.StatusUnprocessableEntity, "invalid action_type for "+req.TemplateType)
		return
	}
	status := req.Status
	if status == "" {
		status = "submitted"
	}
	if status != "draft" && status != "submitted" {
		httpx.Error(w, http.StatusUnprocessableEntity, "status must be draft or submitted")
		return
	}
	orgID, err := uuid.Parse(req.OrganizationID)
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "organization_id is required and must be a uuid")
		return
	}
	if scope := auth.FindScope(p, capCreate); scope != nil && !scope.OrganizationMatches(orgID) {
		httpx.Error(w, http.StatusForbidden, "organization is outside your nicreg:requests:create scope")
		return
	}
	if req.Payload == nil {
		req.Payload = map[string]any{}
	}
	if err := Validate(req.TemplateType, req.ActionType, req.Payload); err != nil {
		writeValidationError(w, err)
		return
	}

	hdr, detail, err := h.runCreate(r.Context(), req, status, orgID, p.Subject)
	if err != nil {
		writeValidationError(w, err) // *ValidationError -> 422; else mapped
		return
	}
	audit.Record(r.Context(), h.Audit, nil, audit.Event{
		Action: "nicreg.create", TargetType: "nic_registration",
		TargetID: hdr.ID.String(),
		Metadata: map[string]any{
			"template_type": req.TemplateType, "organization_id": orgID.String(), "status": status,
		},
	})
	httpx.JSON(w, http.StatusCreated, registrationResponse{Registration: hdr, Detail: detail})
}

// runCreate writes the header + typed detail atomically. When Pool is nil
// (tests) it falls back to autocommit on h.Q.
func (h *Handler) runCreate(ctx context.Context, req createReq, status string, orgID, requester uuid.UUID) (dbq.NicRegistration, any, error) {
	headerParams := dbq.CreateNicRegistrationParams{
		TemplateType:    req.TemplateType,
		ActionType:      req.ActionType,
		OrganizationID:  orgID,
		RequesterUserID: requester,
		Status:          status,
	}
	run := func(q Querier) (dbq.NicRegistration, any, error) {
		hdr, err := q.CreateNicRegistration(ctx, headerParams)
		if err != nil {
			return dbq.NicRegistration{}, nil, err
		}
		detail, err := insertDetail(ctx, q, hdr.ID, req.TemplateType, req.Payload)
		if err != nil {
			return dbq.NicRegistration{}, nil, err
		}
		return hdr, detail, nil
	}
	if h.Pool == nil {
		return run(h.Q)
	}
	tx, err := h.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return dbq.NicRegistration{}, nil, err
	}
	defer func() {
		rbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rbCtx)
	}()
	hdr, detail, err := run(dbq.New(tx))
	if err != nil {
		return dbq.NicRegistration{}, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return dbq.NicRegistration{}, nil, err
	}
	return hdr, detail, nil
}

// ---- list ----

type listResponse struct {
	Items  []dbq.NicRegistration `json:"items"`
	Total  int64                 `json:"total"`
	Limit  int32                 `json:"limit"`
	Offset int32                 `json:"offset"`
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.From(r.Context())
	q := r.URL.Query()
	limit, offset := httpx.PageBounds(q)
	var statusFilter, typeFilter *string
	if v := q.Get("status"); v != "" {
		statusFilter = &v
	}
	if v := q.Get("template_type"); v != "" {
		typeFilter = &v
	}
	orgIDs, scoped := scopedOrgIDs(p, capRead)
	if scoped && len(orgIDs) == 0 {
		httpx.JSON(w, http.StatusOK, listResponse{Items: []dbq.NicRegistration{}, Total: 0, Limit: limit, Offset: offset})
		return
	}
	items, err := h.Q.ListNicRegistrations(r.Context(), dbq.ListNicRegistrationsParams{
		Limit: limit, Offset: offset,
		ScopeOrgIds: orgIDs, StatusFilter: statusFilter, TypeFilter: typeFilter,
	})
	if err != nil {
		mapErr(w, err, "")
		return
	}
	total, err := h.Q.CountNicRegistrations(r.Context(), dbq.CountNicRegistrationsParams{
		ScopeOrgIds: orgIDs, StatusFilter: statusFilter, TypeFilter: typeFilter,
	})
	if err != nil {
		mapErr(w, err, "")
		return
	}
	if items == nil {
		items = []dbq.NicRegistration{}
	}
	httpx.JSON(w, http.StatusOK, listResponse{Items: items, Total: total, Limit: limit, Offset: offset})
}

// loadScoped fetches the registration named by the URL {id} and enforces the
// principal's org-scope for capCode. On any failure it writes the response and
// returns ok=false — a bad id is 400, a missing row 404, and an out-of-scope
// row is masked as 404 so it leaks nothing about orgs the caller can't see.
// Shared by get/submit/cancel; approve and reject use load, as their routes
// need an unlimited grant.
func (h *Handler) loadScoped(w http.ResponseWriter, r *http.Request, capCode string) (auth.Principal, dbq.NicRegistration, bool) {
	p, reg, ok := h.load(w, r)
	if !ok {
		return p, dbq.NicRegistration{}, false
	}
	if scope := auth.FindScope(p, capCode); scope != nil && !scope.OrganizationMatches(reg.OrganizationID) {
		httpx.Error(w, http.StatusNotFound, msgNotFound)
		return p, dbq.NicRegistration{}, false
	}
	return p, reg, true
}

// load is loadScoped without the scope check.
func (h *Handler) load(w http.ResponseWriter, r *http.Request) (auth.Principal, dbq.NicRegistration, bool) {
	p, _ := auth.From(r.Context())
	id, ok := parseUUIDParam(w, r, "id")
	if !ok {
		return p, dbq.NicRegistration{}, false
	}
	reg, err := h.Q.GetNicRegistration(r.Context(), id)
	if err != nil {
		mapErr(w, err, msgNotFound)
		return p, dbq.NicRegistration{}, false
	}
	return p, reg, true
}

// conflictOr409 maps the zero-rows result of an atomic check-and-flip UPDATE
// (the row raced out of the expected status) to a 409 with msg; anything else
// goes through the default error mapping.
func conflictOr409(w http.ResponseWriter, err error, msg string) {
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Error(w, http.StatusConflict, msg)
		return
	}
	mapErr(w, err, msgNotFound)
}

func auditEvent(r *http.Request, h *Handler, action, id string, meta map[string]any) {
	audit.Record(r.Context(), h.Audit, nil, audit.Event{
		Action: action, TargetType: "nic_registration", TargetID: id, Metadata: meta,
	})
}

// ---- get (header + detail) ----

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	_, reg, ok := h.loadScoped(w, r, capRead)
	if !ok {
		return
	}
	detail, err := fetchDetail(r.Context(), h.Q, reg.ID, reg.TemplateType)
	if err != nil {
		mapErr(w, err, msgNotFound)
		return
	}
	httpx.JSON(w, http.StatusOK, registrationResponse{Registration: reg, Detail: detail})
}

// ---- submit (draft -> submitted) ----

func (h *Handler) submit(w http.ResponseWriter, r *http.Request) {
	_, reg, ok := h.loadScoped(w, r, capUpdate)
	if !ok {
		return
	}
	out, err := h.runSubmit(r, reg.ID)
	if err != nil {
		conflictOr409(w, err, "registration is not a draft; cannot submit")
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

// errNotRecorded gives 500, whatever refused the audit row: the caller did
// nothing wrong. audit.Write has logged the cause.
var errNotRecorded = errors.New("the submission could not be recorded in the audit log")

// runSubmit submits the form together with its audit row: approve asks that
// row who the submitter was, so neither may exist without the other. When
// Pool is nil (tests) there is no transaction to undo the first.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AU-12 (Audit Record Generation) — no submission without its audit row
func (h *Handler) runSubmit(r *http.Request, id uuid.UUID) (dbq.NicRegistration, error) {
	run := func(q Querier, rec audit.Recorder) (dbq.NicRegistration, error) {
		out, err := q.SubmitNicRegistration(r.Context(), id)
		if err != nil {
			return dbq.NicRegistration{}, err
		}
		if err := audit.Write(r.Context(), rec, nil, audit.Event{
			Action: "nicreg.submit", TargetType: "nic_registration", TargetID: id.String(),
		}); err != nil {
			return dbq.NicRegistration{}, errNotRecorded
		}
		return out, nil
	}
	if h.Pool == nil {
		return run(h.Q, h.Audit)
	}
	tx, err := h.Pool.BeginTx(r.Context(), pgx.TxOptions{})
	if err != nil {
		return dbq.NicRegistration{}, err
	}
	defer func() {
		rbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rbCtx)
	}()
	q := dbq.New(tx)
	out, err := run(q, q)
	if err != nil {
		return dbq.NicRegistration{}, err
	}
	if err := tx.Commit(r.Context()); err != nil {
		return dbq.NicRegistration{}, err
	}
	return out, nil
}

// ---- cancel (draft|submitted -> cancelled) ----

type notesReq struct {
	Notes *string `json:"notes"`
}

func (h *Handler) cancel(w http.ResponseWriter, r *http.Request) {
	_, reg, ok := h.loadScoped(w, r, capCancel)
	if !ok {
		return
	}
	var body notesReq
	if !httpx.DecodeOptionalJSON(w, r, &body) {
		return
	}
	out, err := h.Q.CancelNicRegistration(r.Context(), dbq.CancelNicRegistrationParams{ID: reg.ID, Notes: body.Notes})
	if err != nil {
		conflictOr409(w, err, "registration is already decided; cannot cancel")
		return
	}
	auditEvent(r, h, "nicreg.cancel", out.ID.String(), nil)
	httpx.JSON(w, http.StatusOK, out)
}

// ---- approve (submitted -> approved, with push_to_arin decision) ----

type approveReq struct {
	PushToArin *bool   `json:"push_to_arin"`
	Notes      *string `json:"notes"`
}

// refuseOwn answers the approval of a form that the caller created or
// submitted, that is still a draft, or whose submitter is unknown. Nobody can
// edit a draft, but someone else can submit it.
//
// A draft is refused before asking for the submitter, so submitting at the
// same moment is no way around this.
//
// POAM: POAM-031 — the submitter is known only from the audit log. A column on
// nic_registrations would be better.
func (h *Handler) refuseOwn(w http.ResponseWriter, r *http.Request, p auth.Principal, reg dbq.NicRegistration) bool {
	if p.Is(reg.RequesterUserID) {
		httpx.Error(w, http.StatusForbidden, auth.MsgOwnRequest)
		return true
	}
	if reg.Status == "draft" {
		httpx.Error(w, http.StatusConflict, msgNotSubmitted)
		return true
	}
	submitter, err := h.Q.GetNicRegistrationSubmitter(r.Context(), dbq.GetNicRegistrationSubmitterParams{ID: reg.ID, UserID: p.Subject})
	if err != nil {
		mapErr(w, err, msgNotFound)
		return true
	}
	if submitter.IsUser && p.Subject != uuid.Nil {
		httpx.Error(w, http.StatusForbidden, auth.MsgOwnRequest)
		return true
	}
	// One INSERT sets both times of a form that is submitted on creation, so
	// they are the same. Otherwise someone submitted it later.
	atCreation := reg.SubmittedAt != nil && reg.SubmittedAt.Equal(reg.CreatedAt)
	if reg.Status == "submitted" && !atCreation && !submitter.Known {
		httpx.Error(w, http.StatusConflict, msgUnknownSubmitter)
		return true
	}
	return false
}

const (
	msgNotSubmitted     = "registration is not submitted; cannot approve"
	msgUnknownSubmitter = "it is not known who submitted this form, so it cannot be approved; reject it and make it again"
)

// approve accepts a form. Nobody approves a form they created or submitted,
// and there is no way around that.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-5 (Separation of Duties), in part — the account that created or submitted a form cannot approve it, and nobody can if the submitter is unknown; one person with two accounts is not detected
func (h *Handler) approve(w http.ResponseWriter, r *http.Request) {
	p, reg, ok := h.load(w, r)
	if !ok || h.refuseOwn(w, r, p, reg) {
		return
	}
	var body approveReq
	if !httpx.DecodeOptionalJSON(w, r, &body) {
		return
	}
	// push_to_arin=true only makes sense for ARIN-eligible templates
	// (network, asn). Guard so a reviewer can't flag a domain/user/etc.
	if body.PushToArin != nil && *body.PushToArin {
		if ts, known := Template(reg.TemplateType); !known || !ts.ArinEligible {
			httpx.Error(w, http.StatusUnprocessableEntity,
				"push_to_arin applies only to network and asn registrations")
			return
		}
	}
	out, err := h.Q.ApproveNicRegistration(r.Context(), dbq.ApproveNicRegistrationParams{
		ID: reg.ID, PushToArin: body.PushToArin, DecidedBy: p.Subject, Notes: body.Notes,
	})
	if err != nil {
		conflictOr409(w, err, msgNotSubmitted)
		return
	}
	auditEvent(r, h, "nicreg.approve", out.ID.String(), map[string]any{"push_to_arin": body.PushToArin})
	httpx.JSON(w, http.StatusOK, out)
}

// ---- reject (submitted -> rejected) ----

func (h *Handler) reject(w http.ResponseWriter, r *http.Request) {
	p, reg, ok := h.load(w, r)
	if !ok {
		return
	}
	var body notesReq
	if !httpx.DecodeOptionalJSON(w, r, &body) {
		return
	}
	out, err := h.Q.RejectNicRegistration(r.Context(), dbq.RejectNicRegistrationParams{
		ID: reg.ID, DecidedBy: p.Subject, Notes: body.Notes,
	})
	if err != nil {
		conflictOr409(w, err, "registration is not submitted; cannot reject")
		return
	}
	auditEvent(r, h, "nicreg.reject", out.ID.String(), nil)
	httpx.JSON(w, http.StatusOK, out)
}
