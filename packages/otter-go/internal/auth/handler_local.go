package auth

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
)

// ---- POST /auth/login (local break-glass) -----------------------------

type loginReq struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// maxLoginBody is far above any valid email and password.
const maxLoginBody = 8 << 10

// login implements the bcrypt break-glass path.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-7 (Unsuccessful Logon Attempts) — see loginLimiter
// - NIST 800-53: AU-2 (Event Logging) — failed and refused sign-ins are audited
// - NIST 800-53: CM-7 (Least Functionality) — DCIM_LOCAL_LOGIN_DISABLED turns the path off
func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	if h.LocalLoginDisabled {
		httpx.Error(w, http.StatusForbidden, "local login is disabled")
		return
	}
	var req loginReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLoginBody)).Decode(&req); err != nil {
		httpx.Error(w, http.StatusBadRequest, "bad request body")
		return
	}
	fail := func(reason string, uid *uuid.UUID) {
		h.auditLoginFailure(r, "auth.login", reason, uid, map[string]any{"method": "local"})
	}
	user, err := h.Q.GetUserByEmail(r.Context(), req.Email)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// The typed address is not recorded: people paste passwords here.
		fail("unknown_account", nil)
	case err != nil:
		httpx.Error(w, http.StatusServiceUnavailable, "auth backend unavailable")
		return
	case !user.IsActive:
		fail(reasonAccountInactive, &user.ID)
	case user.PasswordHash == nil:
		fail("no_local_password", &user.ID)
	}
	if err != nil || !user.IsActive || user.PasswordHash == nil {
		httpx.Error(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	source := sourceIP(r)
	ok, retryAfter, first := h.loginLimit.begin(user.ID, source, time.Now())
	if !ok {
		if first {
			fail("too_many_attempts", &user.ID)
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
		httpx.Error(w, http.StatusTooManyRequests, "too many sign-in attempts; try again later")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(*user.PasswordHash), []byte(req.Password)); err != nil {
		fail("wrong_password", &user.ID)
		httpx.Error(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	h.loginLimit.succeeded(user.ID, source)
	_ = h.Q.UpdateUserLastLogin(r.Context(), user.ID)
	tok, _, err := Mint(h.Mint, user.ID, nil, false)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, "jwt mint failed")
		return
	}
	uid := user.ID
	h.auditAuth(r.Context(), "auth.login", user.ID.String(), &uid, "user:"+user.ID.String(), true,
		map[string]any{"method": "local", "email": user.Email})
	httpx.JSON(w, http.StatusOK, tokenOut{AccessToken: tok, ExpiresIn: h.Mint.TTLSecond})
}

// ---- POST /auth/logout (jti revocation) -------------------------------

// logout is idempotent: a missing/malformed/expired bearer still
// returns 204. We decode without verifying exp so a near-expiry logout
// still revokes; we *do* verify the signature so an attacker can't
// poison revoked_jtis with fabricated jtis.
func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	raw, ok := bearerToken(r)
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// Parse without exp/nbf checks; verify signature only.
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{"HS256"}),
		jwt.WithoutClaimsValidation(),
	)
	claims := jwt.MapClaims{}
	if _, err := parser.ParseWithClaims(raw, claims, func(t *jwt.Token) (any, error) {
		return h.Mint.Secret, nil
	}); err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	jti, _ := claims["jti"].(string)
	if jti == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	expiresAt := time.Now()
	if v, ok := claims["exp"].(float64); ok {
		expiresAt = time.Unix(int64(v), 0)
	}
	var userPtr *uuid.UUID
	if sub, _ := claims["sub"].(string); sub != "" {
		if u, err := uuid.Parse(sub); err == nil {
			userPtr = &u
		}
	}
	reason := "user_logout"
	_ = h.Q.InsertRevokedJti(r.Context(), dbq.InsertRevokedJtiParams{
		Jti: jti, UserID: userPtr, Reason: &reason, ExpiresAt: expiresAt,
	})
	var subLabel string
	if userPtr != nil {
		subLabel = "user:" + userPtr.String()
	}
	h.auditAuth(r.Context(), "auth.logout", jti, userPtr, subLabel, true,
		map[string]any{"jti": jti})
	w.WriteHeader(http.StatusNoContent)
}

// ---- /auth/tokens CRUD ------------------------------------------------

type apiTokenOut struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	PermissionCodes []string   `json:"permission_codes"`
	ScopeJson       any        `json:"scope_json"`
	CreatedAt       time.Time  `json:"created_at"`
	ExpiresAt       *time.Time `json:"expires_at"`
	LastUsedAt      *time.Time `json:"last_used_at"`
	Revoked         bool       `json:"revoked"`
	Plaintext       string     `json:"plaintext,omitempty"`
}

func marshalApiToken(t dbq.ApiToken) apiTokenOut {
	codes, _ := decodeStringArray(t.PermissionCodes)
	var scope any
	if len(t.ScopeJson) > 0 {
		_ = json.Unmarshal(t.ScopeJson, &scope)
	}
	if scope == nil {
		scope = map[string]any{}
	}
	return apiTokenOut{
		ID: t.ID.String(), Name: t.Name, PermissionCodes: codes, ScopeJson: scope,
		CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt, LastUsedAt: t.LastUsedAt,
		Revoked: t.Revoked,
	}
}

func (h *Handler) listTokens(w http.ResponseWriter, r *http.Request) {
	p, ok := From(r.Context())
	if !ok {
		httpx.Error(w, http.StatusUnauthorized, "no principal")
		return
	}
	if !HasCapability(p.Capabilities, "admin:api-tokens:read") {
		httpx.Error(w, http.StatusForbidden, "admin:api-tokens:read required")
		return
	}
	rows, err := h.Q.ListApiTokensByOwner(r.Context(), p.Subject)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, "list failed")
		return
	}
	out := make([]apiTokenOut, 0, len(rows))
	for _, t := range rows {
		out = append(out, marshalApiToken(t))
	}
	httpx.JSON(w, http.StatusOK, out)
}

type tokenIssueReq struct {
	Name            string     `json:"name"`
	PermissionCodes []string   `json:"permission_codes"`
	ScopeJson       any        `json:"scope_json"`
	ExpiresAt       *time.Time `json:"expires_at"`
}

func (h *Handler) issueToken(w http.ResponseWriter, r *http.Request) {
	p, ok := From(r.Context())
	if !ok {
		httpx.Error(w, http.StatusUnauthorized, "no principal")
		return
	}
	if !HasCapability(p.Capabilities, "admin:api-tokens:create") {
		httpx.Error(w, http.StatusForbidden, "admin:api-tokens:create required")
		return
	}
	var req tokenIssueReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpx.Error(w, http.StatusBadRequest, "bad request body")
		return
	}
	if req.Name == "" {
		httpx.Error(w, http.StatusBadRequest, "name required")
		return
	}
	// A token has its owner's scopes and no others. Storing a scope_json
	// would make it look narrower than it is.
	if m, isObject := req.ScopeJson.(map[string]any); req.ScopeJson != nil && (!isObject || len(m) > 0) {
		httpx.Error(w, http.StatusBadRequest, "scope_json is not supported: a token has the scopes of its owner's roles")
		return
	}
	// Malformed codes 400 before the escalation check. Without this a
	// `*` holder — who passes HasCapability for ANY string — could
	// persist typos onto a token and only notice when the token's
	// requests 403. Catalog membership can't be checked here (importing
	// internal/admin's capabilityCatalog would be an import cycle, admin
	// already imports auth), so this is shape-only; see
	// validTokenCapability.
	for _, code := range req.PermissionCodes {
		if !validTokenCapability(code) {
			httpx.Error(w, http.StatusBadRequest, "malformed capability code: "+code)
			return
		}
	}
	// No-escalation: every requested code must be granted by an
	// existing capability the issuer holds (exact or wildcard match).
	// A `*` holder passes for every code, so wildcard admins can issue
	// granular tokens they'd otherwise "not hold" literally.
	var extra []string
	for _, code := range req.PermissionCodes {
		if !HasCapability(p.Capabilities, code) {
			extra = append(extra, code)
		}
	}
	if len(extra) > 0 {
		httpx.Error(w, http.StatusForbidden, "cannot grant capabilities you don't hold")
		return
	}
	permJSON, _ := json.Marshal(req.PermissionCodes)
	raw, digest, err := generateAPIToken()
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, "token generation failed")
		return
	}
	tok, err := h.Q.CreateApiToken(r.Context(), dbq.CreateApiTokenParams{
		Name:            req.Name,
		OwnerUserID:     p.Subject,
		TokenHash:       digest,
		PermissionCodes: permJSON,
		ScopeJson:       []byte("{}"),
		ExpiresAt:       req.ExpiresAt,
	})
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, "token persist failed")
		return
	}
	out := marshalApiToken(tok)
	out.Plaintext = raw // only returned on first creation
	sub := p.Subject
	h.auditAuth(r.Context(), "api_token.create", tok.ID.String(), &sub, p.Label, true,
		map[string]any{"name": req.Name, "permission_codes": req.PermissionCodes})
	httpx.JSON(w, http.StatusOK, out)
}

func (h *Handler) revokeToken(w http.ResponseWriter, r *http.Request) {
	p, ok := From(r.Context())
	if !ok {
		httpx.Error(w, http.StatusUnauthorized, "no principal")
		return
	}
	if !HasCapability(p.Capabilities, "admin:api-tokens:delete") {
		httpx.Error(w, http.StatusForbidden, "admin:api-tokens:delete required")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "id is not a uuid")
		return
	}
	tok, err := h.Q.GetApiToken(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Error(w, http.StatusNotFound, "token not found")
			return
		}
		httpx.Error(w, http.StatusInternalServerError, "lookup failed")
		return
	}
	// Anyone with the capability may revoke their own tokens. Other people's
	// are not tied to a site, so that needs the capability without a limit.
	if tok.OwnerUserID != p.Subject && !HoldsGlobally(p, "admin:api-tokens:delete") {
		httpx.Error(w, http.StatusForbidden, "revoking another user's token needs admin:api-tokens:delete without a scope limit")
		return
	}
	if err := h.Q.RevokeApiToken(r.Context(), id); err != nil {
		httpx.Error(w, http.StatusInternalServerError, "revoke failed")
		return
	}
	sub := p.Subject
	h.auditAuth(r.Context(), "api_token.revoke", id.String(), &sub, p.Label, true, nil)
	httpx.JSON(w, http.StatusOK, map[string]bool{"revoked": true})
}
