package admin

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/audit"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
	"github.com/usg-dcim/packages/otter-go/internal/localpw"
)

type setPasswordReq struct {
	Password string `json:"password"`
}

// setUserPassword implements POST /admin/users/{id}/password — local
// password set/reset for admin-created users (UX-debt batch). Before
// this endpoint, a user created through the admin UI could never
// obtain a local password: createUser has no password field (by
// design — the admin shouldn't pick it silently) and no other writer
// of users.password_hash exists outside the OIDC upsert path.
func (h *Handler) setUserPassword(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "id is not a uuid")
		return
	}
	var req setPasswordReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.Error(w, http.StatusBadRequest, "bad request body")
		return
	}
	hash, err := localpw.Hash(req.Password)
	if errors.Is(err, localpw.ErrTooShort) || errors.Is(err, localpw.ErrTooLong) {
		httpx.Error(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, "password hashing failed")
		return
	}
	rows, err := h.Q.SetUserPasswordHash(r.Context(), dbq.SetUserPasswordHashParams{
		PasswordHash: hash, ID: id,
	})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	if rows == 0 {
		httpx.Error(w, http.StatusNotFound, "user not found")
		return
	}
	// Audit the act, never the material: no password, no hash, in the
	// metadata (or anywhere else in the row).
	audit.Record(r.Context(), h.Audit, nil, audit.Event{
		Action: "admin.user.password_set", TargetType: "user", TargetID: id.String(),
	})
	w.WriteHeader(http.StatusNoContent)
}
