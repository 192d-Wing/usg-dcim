package auth

import (
	"errors"
	"net/http"
	"sort"

	"github.com/go-chi/chi/v5"

	"github.com/usg-dcim/packages/otter-go/internal/httpx"
)

// Handler mounts the read + OIDC auth endpoints under /auth/. Local
// /auth/login, /auth/refresh, /auth/logout (jti revocation), and the
// /auth/tokens CRUD endpoints ship in PR 37.
type Handler struct {
	Q      Querier
	OIDC   *OIDC         // nil when DCIM_OIDC_ISSUER unset; the OIDC handlers 400 in that case
	Mint   MintConfig    // session-JWT signing config; matches the verifier's PrimarySecret
	Fernet FernetConfig  // refresh-token at-rest encryption; empty Keys → plaintext fallback
	Audit  AuditRecorder // nil-safe; when set, login/logout/token-CRUD/refresh write audit rows
	// Mode is OTTER_AUTH_MODE. In console mode the standalone session
	// routes (login, logout, refresh, oidc/*) are refused with 404; in
	// both mode they are refused for requests that carry a console
	// assertion. Zero value = standalone.
	Mode AuthMode
	// LocalLoginDisabled is DCIM_LOCAL_LOGIN_DISABLED: /auth/login is
	// refused and /auth/methods reports local=false.
	LocalLoginDisabled bool

	loginLimit loginLimiter
	failAudit  failAudit
}

// standaloneOnly refuses standalone session routes when the console owns
// the session.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: CM-7 (Least Functionality) — standalone login surface disabled in console mode
func (h *Handler) standaloneOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.Mode == ModeConsole ||
			(h.Mode == ModeBoth && len(r.Header.Values(ConsoleAssertionHeader)) > 0) {
			httpx.Error(w, http.StatusNotFound, "not available in console auth mode")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Mount registers every /auth/* route under the parent router's
// existing middleware chain. The split between public-routes (no
// bearer required: login, OIDC begin/callback/logout, refresh,
// logout) and authenticated-routes (/me, /tokens CRUD) is internal:
// pass a non-nil authMW and the authenticated half gets wrapped
// inside chi.With(authMW); pass nil and ALL routes inherit the
// caller's middleware. Production main.go passes the Verifying
// middleware so unauthenticated login attempts can still reach
// publicRoutes without being 401'd before the handler runs; tests
// that pre-inject a Principal can pass nil and exercise both halves
// through the same chain.
func (h *Handler) Mount(r chi.Router, authMW ...func(http.Handler) http.Handler) {
	r.Route("/auth", func(r chi.Router) {
		h.publicRoutes(r)
		if len(authMW) == 0 || authMW[0] == nil {
			h.authenticatedRoutes(r)
			return
		}
		r.Group(func(r chi.Router) {
			r.Use(authMW[0])
			h.authenticatedRoutes(r)
		})
	})
}

// publicRoutes wires the no-bearer-required half of /auth. Used by
// both Mount (single-chain) and MountPublic (split-chain) so the
// route list lives in exactly one place.
func (h *Handler) publicRoutes(r chi.Router) {
	// /methods is public by design — it tells the (unauthenticated)
	// login screen which sign-in paths this deployment supports.
	r.Get("/methods", h.methods)
	r = r.With(h.standaloneOnly)
	r.Get("/oidc/login", h.oidcLogin)
	r.Get("/oidc/callback", h.oidcCallback)
	r.Get("/oidc/logout", h.oidcLogout)
	r.Post("/login", h.login)
	// /logout is idempotent — handler 204s on missing/invalid bearer
	// (handler_local.go) so SPA can call it unconditionally on
	// session expiry without first checking whether a session exists.
	r.Post("/logout", h.logout)
	// /refresh decodes the bearer with WithoutClaimsValidation so an
	// expired session can still mint a new JWT off the IdP refresh
	// token. Cannot sit behind Verifying — that would 401 first.
	r.Post("/refresh", h.refresh)
}

// authenticatedRoutes wires the half of /auth that requires a valid
// session. Caller has already attached Verifying.
func (h *Handler) authenticatedRoutes(r chi.Router) {
	r.Get("/me", h.me)
	// /tokens gates are doubly enforced. The middleware wrap is the
	// grep-able route-layer convention (matches admin, audit,
	// telemetry, lir, alerts, …) and the canonical 403 path. The
	// inline HasCapability checks in handler_local.go remain as
	// belt-and-suspenders so a future refactor that removes either
	// layer still fails closed. issueToken additionally walks the
	// requested permission_codes inline for no-escalation — that
	// data check can't move to middleware.
	r.With(RequireCapability("admin:api-tokens:read")).Get("/tokens", h.listTokens)
	r.With(RequireCapability("admin:api-tokens:create")).Post("/tokens", h.issueToken)
	r.With(RequireCapability("admin:api-tokens:delete")).Delete("/tokens/{id}", h.revokeToken)
}

type meUser struct {
	ID    string `json:"id"`
	Email string `json:"email"`
}

type meResponse struct {
	User         *meUser  `json:"user"`
	ViaToken     bool     `json:"via_token"`
	Capabilities []string `json:"capabilities"`
	// UnlimitedCapabilities are the entries of Capabilities held without a
	// scope limit. For display only: every route checks again.
	UnlimitedCapabilities []string `json:"unlimited_capabilities"`
	// AuthMode is how this request authenticated: "console" (gateway
	// assertion), "oidc" (session JWT for an SSO-linked user), "local"
	// (session JWT for a password user) or "api_token". Additive field.
	AuthMode string `json:"auth_mode"`
}

func (h *Handler) me(w http.ResponseWriter, r *http.Request) {
	p, ok := From(r.Context())
	if !ok {
		httpx.Error(w, http.StatusUnauthorized, "no principal")
		return
	}
	caps := append([]string(nil), p.Capabilities...)
	sort.Strings(caps)
	unlimited := make([]string, 0, len(caps)) // [] in JSON, never null
	for _, c := range caps {
		if HoldsGlobally(p, c) {
			unlimited = append(unlimited, c)
		}
	}
	resp := meResponse{ViaToken: false, Capabilities: caps, UnlimitedCapabilities: unlimited, AuthMode: p.Method}
	if u, err := h.Q.GetUser(r.Context(), p.Subject); err == nil {
		resp.User = &meUser{ID: u.ID.String(), Email: u.Email}
		if resp.AuthMode == "" {
			resp.AuthMode = "local"
			if u.SsoSubject != nil && *u.SsoSubject != "" {
				resp.AuthMode = "oidc"
			}
		}
	} else {
		resp.User = &meUser{ID: p.Subject.String()}
		if resp.AuthMode == "" {
			resp.AuthMode = "local"
		}
	}
	httpx.JSON(w, http.StatusOK, resp)
}

// oidcLogin redirects the browser to the IdP. state + nonce are
// forwarded verbatim; the SPA mints them before the navigation and
// re-validates on callback (CSRF and id_token-substitution defenses).
func (h *Handler) oidcLogin(w http.ResponseWriter, r *http.Request) {
	if h.OIDC == nil {
		httpx.Error(w, http.StatusBadRequest, "OIDC not configured")
		return
	}
	q := r.URL.Query()
	url := h.OIDC.LoginURL(q.Get("state"), q.Get("nonce"), q.Get("redirect_uri"))
	http.Redirect(w, r, url, http.StatusFound)
}

// tokenOut mirrors Python TokenOut so the SPA's existing parser keeps
// working unchanged. id_token is echoed back for RP-initiated logout
// later via /oidc/logout's id_token_hint.
type tokenOut struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
	IDToken     string `json:"id_token,omitempty"`
}

// oidcCallback runs the code-exchange chain, upserts the user, and
// returns a freshly-minted session JWT. The SPA stashes both the
// access_token (for our APIs) and the id_token (for IdP logout).
func (h *Handler) oidcCallback(w http.ResponseWriter, r *http.Request) {
	if h.OIDC == nil {
		httpx.Error(w, http.StatusBadRequest, "OIDC not configured")
		return
	}
	q := r.URL.Query()
	code := q.Get("code")
	if code == "" {
		httpx.Error(w, http.StatusBadRequest, "code required")
		return
	}
	res, err := h.OIDC.HandleCode(r.Context(), code, q.Get("nonce"), q.Get("redirect_uri"))
	if err != nil {
		httpx.Error(w, http.StatusUnauthorized, err.Error())
		return
	}
	user, err := upsertOidcUser(r.Context(), h.Q, res.Subject, res.Email, res.Name, res.EmailVerified)
	switch {
	case errors.Is(err, errInactiveUser):
		h.auditLoginFailure(r, "auth.oidc_login", reasonAccountInactive, &user.ID, map[string]any{"method": "oidc", "sub": res.Subject})
		httpx.Error(w, http.StatusForbidden, "account disabled")
		return
	case errors.Is(err, errEmailTaken):
		h.auditLoginFailure(r, "auth.oidc_login", "email_taken", &user.ID, map[string]any{"method": "oidc", "sub": res.Subject, "email_verified": res.EmailVerified})
		httpx.Error(w, http.StatusForbidden, "this email belongs to an existing DCIM account that cannot be linked automatically; contact an administrator")
		return
	case err != nil:
		httpx.Error(w, http.StatusInternalServerError, "user upsert failed")
		return
	}
	tok, _, err := Mint(h.Mint, user.ID, res.IdpRoles, res.MFA)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, "jwt mint failed")
		return
	}
	uid := user.ID
	h.auditAuth(r.Context(), "auth.oidc_login", user.ID.String(), &uid, "user:"+user.ID.String(), true,
		map[string]any{"method": "oidc", "sub": res.Subject, "email": res.Email, "mfa": res.MFA})
	httpx.JSON(w, http.StatusOK, tokenOut{
		AccessToken: tok,
		ExpiresIn:   h.Mint.TTLSecond,
		IDToken:     res.IDToken,
	})
}

// oidcLogout 302s to the IdP's end_session_endpoint. Falls back to
// post_logout_redirect_uri (or /login) when OIDC isn't configured or
// the IdP didn't advertise end_session_endpoint.
func (h *Handler) oidcLogout(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	fallback := q.Get("post_logout_redirect_uri")
	if fallback == "" {
		fallback = "/login"
	}
	if h.OIDC == nil {
		http.Redirect(w, r, fallback, http.StatusFound)
		return
	}
	url := h.OIDC.EndSessionURL(q.Get("id_token_hint"), q.Get("post_logout_redirect_uri"))
	if url == "" {
		http.Redirect(w, r, fallback, http.StatusFound)
		return
	}
	http.Redirect(w, r, url, http.StatusFound)
}
