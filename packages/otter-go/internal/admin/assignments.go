// PR 76 — /admin/users/{id}/assignments + /admin/assignments CRUD.
//
// An assignment links a User to a Role + 0..N scope rows. Scopes
// are ABAC dimensions (region/site/fabric/etc.) — the scope_type
// enum is shared with oidc_role_mappings.scope_dimension.
//
// An assignment without scope rows is unlimited, so the assignment and
// its scope rows are always written in one transaction (inTx).
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/audit"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
)

// validScopeTypes mirrors the scope_type pg enum. Drops here also
// drop in role_scopes / oidc_role_mappings.
var validScopeTypes = map[string]struct{}{
	"global": {}, "region": {}, "site": {}, "site_group": {},
	"enclave": {}, "organization": {}, "fabric": {}, "classification": {},
}

// ---- response shapes ----

type scopeRowOut struct {
	ID        uuid.UUID `json:"id"`
	ScopeType string    `json:"scope_type"`
	TargetID  *string   `json:"target_id"`
}

type assignmentOut struct {
	ID       uuid.UUID     `json:"id"`
	UserID   uuid.UUID     `json:"user_id"`
	RoleID   uuid.UUID     `json:"role_id"`
	RoleName string        `json:"role_name"`
	Scopes   []scopeRowOut `json:"scopes"`
}

// ---- list per user ----

func (h *Handler) listUserAssignments(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "id is not a uuid")
		return
	}
	// 404 if the user doesn't exist — matches Python (operator
	// listing a nonexistent user gets a clear error rather than
	// an empty array).
	if _, err := h.Q.GetUser(r.Context(), id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Error(w, http.StatusNotFound, "user not found")
			return
		}
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	rows, err := h.Q.ListUserAssignments(r.Context(), id)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	out, err := h.hydrateAssignments(r.Context(), rows)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

// hydrateAssignments turns N user_role rows into N assignmentOut
// in O(2) round-trips (one for scopes, one for role names) rather
// than N+1.
func (h *Handler) hydrateAssignments(
	ctx context.Context, rows []dbq.UserRole,
) ([]assignmentOut, error) {
	if len(rows) == 0 {
		return []assignmentOut{}, nil
	}
	assignmentIDs := make([]uuid.UUID, len(rows))
	roleIDs := make([]uuid.UUID, 0, len(rows))
	for i, r := range rows {
		assignmentIDs[i] = r.ID
		roleIDs = append(roleIDs, r.RoleID)
	}
	scopeRows, err := h.Q.ListRoleScopesByAssignments(ctx, assignmentIDs)
	if err != nil {
		return nil, err
	}
	scopesByAssignment := make(map[uuid.UUID][]scopeRowOut, len(rows))
	for _, s := range scopeRows {
		scopesByAssignment[s.AssignmentID] = append(scopesByAssignment[s.AssignmentID],
			scopeRowOut{ID: s.ID, ScopeType: s.ScopeType, TargetID: s.TargetID})
	}
	names, err := h.Q.GetRoleNamesByIDs(ctx, roleIDs)
	if err != nil {
		return nil, err
	}
	nameByID := make(map[uuid.UUID]string, len(names))
	for _, n := range names {
		nameByID[n.ID] = n.Name
	}
	out := make([]assignmentOut, len(rows))
	for i, r := range rows {
		name := nameByID[r.RoleID]
		if name == "" {
			name = "(unknown)"
		}
		out[i] = assignmentOut{
			ID: r.ID, UserID: r.UserID, RoleID: r.RoleID,
			RoleName: name,
			Scopes:   scopesByAssignment[r.ID],
		}
		if out[i].Scopes == nil {
			out[i].Scopes = []scopeRowOut{}
		}
	}
	return out, nil
}

// ---- create ----

type scopeRowIn struct {
	ScopeType string  `json:"scope_type"`
	TargetID  *string `json:"target_id"`
}

type assignmentCreateReq struct {
	UserID uuid.UUID    `json:"user_id"`
	RoleID uuid.UUID    `json:"role_id"`
	Scopes []scopeRowIn `json:"scopes"`
}

// maxScopeTarget is the length of role_scopes.target_id, in characters.
const maxScopeTarget = 255

// uuidScopeTypes are the scope types whose target is the id of a row.
// Enclaves and classifications are free text.
var uuidScopeTypes = map[string]struct{}{
	"region": {}, "site": {}, "site_group": {}, "organization": {}, "fabric": {},
}

// checkAssignmentScopes reports whether an assignment may be saved with
// these scopes, and writes a 400 when it may not. It rewrites ids to their
// usual form, the one the rest of the database uses.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: SI-10 (Information Input Validation) — assignment scopes must name an existing target
func (h *Handler) checkAssignmentScopes(w http.ResponseWriter, r *http.Request, scopes []scopeRowIn) bool {
	for i := range scopes {
		if msg := checkScopeRow(scopes[i]); msg != "" {
			httpx.Error(w, http.StatusBadRequest, msg)
			return false
		}
		if _, ok := uuidScopeTypes[scopes[i].ScopeType]; ok && !h.resolveScopeID(w, r, &scopes[i]) {
			return false
		}
	}
	return true
}

// checkScopeRow returns what is wrong with a scope as sent, or "".
func checkScopeRow(s scopeRowIn) string {
	if _, ok := validScopeTypes[s.ScopeType]; !ok {
		return "unknown scope_type " + s.ScopeType
	}
	target := ""
	if s.TargetID != nil {
		target = *s.TargetID
	}
	if utf8.RuneCountInString(target) > maxScopeTarget {
		return "target_id is longer than 255 characters"
	}
	if s.ScopeType != "global" && strings.TrimSpace(target) == "" {
		return "target_id required with scope_type " + s.ScopeType
	}
	return ""
}

// resolveScopeID checks that the target, which checkScopeRow has found to be
// set, is the id of an existing row, and puts it in its usual form.
func (h *Handler) resolveScopeID(w http.ResponseWriter, r *http.Request, s *scopeRowIn) bool {
	id, err := uuid.Parse(*s.TargetID)
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "target_id must be the id of a "+s.ScopeType)
		return false
	}
	target := id.String()
	n, err := h.Q.CountScopeTargetMatches(r.Context(), dbq.CountScopeTargetMatchesParams{Dimension: s.ScopeType, Target: target})
	if err != nil {
		httpx.WriteMapped(w, err)
		return false
	}
	if n == 0 {
		httpx.Error(w, http.StatusBadRequest, "target_id does not match any "+s.ScopeType)
		return false
	}
	s.TargetID = &target
	return true
}

// inTx runs fn in one transaction, so that all of its writes are kept or
// none.
func (h *Handler) inTx(ctx context.Context, fn func(Querier) error) error {
	if h.Pool == nil {
		return fn(h.Q)
	}
	return pgx.BeginTxFunc(ctx, h.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error { return fn(dbq.New(tx)) })
}

func (h *Handler) createAssignment(w http.ResponseWriter, r *http.Request) {
	var req assignmentCreateReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil ||
		req.UserID == uuid.Nil || req.RoleID == uuid.Nil {
		httpx.Error(w, http.StatusBadRequest, "user_id and role_id required")
		return
	}
	if !h.checkAssignmentScopes(w, r, req.Scopes) {
		return
	}
	// Verify both sides exist (separate 404s so the operator sees
	// which one was wrong).
	if _, err := h.Q.GetUser(r.Context(), req.UserID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Error(w, http.StatusNotFound, "user not found")
			return
		}
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	role, err := h.Q.GetAdminRole(r.Context(), req.RoleID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Error(w, http.StatusNotFound, "role not found")
			return
		}
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	if !mayGrantRole(w, r, role) {
		return
	}
	// Dup-check: a (user, role) pair can only be assigned once.
	// The UNIQUE constraint would catch a race but the pre-check
	// gives a clean 409.
	if _, err := h.Q.FindUserRoleByUserAndRole(r.Context(), dbq.FindUserRoleByUserAndRoleParams{UserID: req.UserID, RoleID: req.RoleID}); err == nil {
		httpx.Error(w, http.StatusConflict, "user is already assigned to this role")
		return
	} else if !errors.Is(err, pgx.ErrNoRows) {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	var assignment dbq.UserRole
	err = h.inTx(r.Context(), func(q Querier) (err error) {
		if assignment, err = q.CreateUserRole(r.Context(), dbq.CreateUserRoleParams{UserID: req.UserID, RoleID: req.RoleID}); err != nil {
			return err
		}
		for _, s := range req.Scopes {
			if _, err := q.CreateRoleScope(r.Context(), dbq.CreateRoleScopeParams{
				AssignmentID: assignment.ID, ScopeType: s.ScopeType, TargetID: s.TargetID,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		httpx.WriteMapped(w, err)
		return
	}
	audit.Record(r.Context(), h.Audit, nil, audit.Event{
		Action:     "role_assignment.create",
		TargetType: "user_role",
		TargetID:   assignment.ID.String(),
	})
	out, err := h.hydrateAssignments(r.Context(), []dbq.UserRole{assignment})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusCreated, out[0])
}

// ---- delete ----

func (h *Handler) deleteAssignment(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "id is not a uuid")
		return
	}
	// Pre-lookup so we 404 distinctly from "delete touched 0 rows."
	if _, err := h.Q.GetUserRole(r.Context(), id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Error(w, http.StatusNotFound, "assignment not found")
			return
		}
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	// Scope rows first — the FK has no ON DELETE behavior so the
	// parent delete would error if children still existed.
	if err := h.inTx(r.Context(), func(q Querier) error {
		if err := q.DeleteRoleScopesForAssignment(r.Context(), id); err != nil {
			return err
		}
		_, err := q.DeleteUserRole(r.Context(), id)
		return err
	}); err != nil {
		httpx.WriteMapped(w, err)
		return
	}
	audit.Record(r.Context(), h.Audit, nil, audit.Event{
		Action: "role_assignment.delete", TargetType: "user_role", TargetID: id.String(),
	})
	w.WriteHeader(http.StatusNoContent)
}
