package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/clientip"
)

// memQ keeps users in memory so a whole sign-in can run end to end.
type memQ struct {
	fakeQ
	users map[uuid.UUID]dbq.User
	audit []dbq.InsertAuditLogParams
}

func (q *memQ) find(match func(dbq.User) bool) (dbq.User, error) {
	for _, u := range q.users {
		if match(u) {
			return u, nil
		}
	}
	return dbq.User{}, pgx.ErrNoRows
}
func (q *memQ) GetUser(_ context.Context, id uuid.UUID) (dbq.User, error) {
	return q.find(func(u dbq.User) bool { return u.ID == id })
}
func (q *memQ) GetUserByEmail(_ context.Context, email string) (dbq.User, error) {
	return q.find(func(u dbq.User) bool { return u.Email == email })
}
func (q *memQ) GetUserBySsoSubject(_ context.Context, sub string) (dbq.User, error) {
	return q.find(func(u dbq.User) bool { return u.SsoSubject != nil && *u.SsoSubject == sub })
}
func (q *memQ) CreateOidcUser(_ context.Context, a dbq.CreateOidcUserParams) (dbq.User, error) {
	u := dbq.User{ID: uuid.New(), Email: a.Email, SsoSubject: a.SsoSubject, IsActive: true}
	q.users[u.ID] = u
	return u, nil
}
func (q *memQ) UpdateOidcUserOnLogin(_ context.Context, a dbq.UpdateOidcUserOnLoginParams) (dbq.User, error) {
	u := q.users[a.ID]
	u.SsoSubject = a.SsoSubject
	q.users[a.ID] = u
	return u, nil
}
func (q *memQ) InsertAuditLog(_ context.Context, a dbq.InsertAuditLogParams) error {
	q.audit = append(q.audit, a)
	return nil
}
func (q *memQ) add(u dbq.User) dbq.User {
	u.ID = uuid.New()
	q.users[u.ID] = u
	return u
}
func (q *memQ) setActive(id uuid.UUID, active bool) {
	u := q.users[id]
	u.IsActive = active
	q.users[id] = u
}

func (q *memQ) failures(action, reason string) int {
	n := 0
	for _, a := range q.audit {
		if a.Action == action && !a.Success && strings.Contains(string(a.MetadataJson), `"reason":"`+reason+`"`) {
			n++
		}
	}
	return n
}

// fakeIdP is a minimal OIDC provider; claims go into the next id_token.
type fakeIdP struct {
	*httptest.Server
	claims jwt.MapClaims
}

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	idp := &fakeIdP{Server: httptest.NewServer(mux)}
	t.Cleanup(idp.Close)
	reply := func(path string, body func() any) {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(body())
		})
	}
	b64 := base64.RawURLEncoding
	reply("/.well-known/openid-configuration", func() any {
		return map[string]any{
			"issuer": idp.URL, "authorization_endpoint": idp.URL + "/auth",
			"token_endpoint": idp.URL + "/token", "jwks_uri": idp.URL + "/keys",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		}
	})
	reply("/keys", func() any {
		return map[string]any{"keys": []any{map[string]any{
			"kty": "RSA", "kid": "1", "alg": "RS256", "use": "sig",
			"n": b64.EncodeToString(key.N.Bytes()), "e": b64.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}}
	})
	reply("/token", func() any {
		c := jwt.MapClaims{"iss": idp.URL, "aud": "dcim-spa", "nonce": "n", "exp": time.Now().Add(time.Minute).Unix()}
		for k, v := range idp.claims {
			c[k] = v
		}
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, c)
		tok.Header["kid"] = "1"
		signed, err := tok.SignedString(key)
		if err != nil {
			t.Error(err)
		}
		return map[string]any{"access_token": "x", "token_type": "Bearer", "id_token": signed}
	})
	return idp
}

type signInEnv struct {
	t   *testing.T
	q   *memQ
	h   *Handler
	idp *fakeIdP
	r   http.Handler
}

func newSignInEnv(t *testing.T) *signInEnv {
	t.Helper()
	idp := newFakeIdP(t)
	o, err := NewOIDC(context.Background(), OIDCConfig{
		Issuer: idp.URL, ClientID: "dcim-spa", ClientSecret: "s", RedirectURI: "http://x/cb",
	})
	if err != nil {
		t.Fatal(err)
	}
	q := &memQ{users: map[uuid.UUID]dbq.User{}}
	h := &Handler{Q: q, OIDC: o, Audit: q, Mint: MintConfig{Secret: []byte("s"), TTLSecond: 60}}
	r := chi.NewRouter()
	h.Mount(r, Verifying(nopLogger(), q, VerifierConfig{PrimarySecret: h.Mint.Secret}))
	return &signInEnv{t: t, q: q, h: h, idp: idp, r: r}
}

func (e *signInEnv) do(method, path, bearer, addr, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if addr != "" {
		req.RemoteAddr = addr
	}
	rec := httptest.NewRecorder()
	e.r.ServeHTTP(rec, req)
	return rec
}

func (e *signInEnv) sso(claims jwt.MapClaims) (int, string) {
	e.idp.claims = claims
	rec := e.do("GET", "/auth/oidc/callback?code=x&nonce=n", "", "", "")
	var out tokenOut
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.AccessToken
}

func (e *signInEnv) login(email, password, addr string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(loginReq{Email: email, Password: password})
	return e.do("POST", "/auth/login", "", addr, string(body))
}

func passwordHash(t *testing.T, pw string) *string {
	t.Helper()
	b, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return ptr(string(b))
}

func TestSSO_AccountLinking(t *testing.T) {
	const email = "admin@example.test"
	verified := jwt.MapClaims{"sub": "new", "email": email, "email_verified": true}
	for _, tc := range []struct {
		name     string
		existing dbq.User
		claims   jwt.MapClaims
		want     int
	}{
		{"pre-created account, verified email", dbq.User{}, verified, http.StatusOK},
		{"unverified email", dbq.User{}, jwt.MapClaims{"sub": "new", "email": email, "email_verified": false}, http.StatusForbidden},
		{"no email_verified claim", dbq.User{}, jwt.MapClaims{"sub": "new", "email": email}, http.StatusForbidden},
		{"username that looks like the email", dbq.User{}, jwt.MapClaims{"sub": "new", "preferred_username": email, "email_verified": true}, http.StatusForbidden},
		{"local password account", dbq.User{PasswordHash: ptr("hash")}, verified, http.StatusForbidden},
		{"linked to another identity", dbq.User{SsoSubject: ptr("old")}, verified, http.StatusForbidden},
		{"own account, email no longer verified", dbq.User{SsoSubject: ptr("new")}, jwt.MapClaims{"sub": "new", "email": email}, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSignInEnv(t)
			tc.existing.Email, tc.existing.IsActive = email, true
			u := e.q.add(tc.existing)
			code, tok := e.sso(tc.claims)
			if code != tc.want || (tok != "") != (tc.want == http.StatusOK) {
				t.Fatalf("callback = %d (token: %t), want %d", code, tok != "", tc.want)
			}
			if tc.want == http.StatusOK {
				if got := e.q.users[u.ID].SsoSubject; got == nil || *got != "new" {
					t.Errorf("sso_subject = %v, want new", got)
				}
				return
			}
			if after := e.q.users[u.ID]; after.SsoSubject != tc.existing.SsoSubject {
				t.Error("refused sign-in changed the account")
			}
			if e.q.failures("auth.oidc_login", "email_taken") != 1 {
				t.Error("refusal not audited")
			}
		})
	}
}

func TestDisabledUser_LosesEverySignIn(t *testing.T) {
	e := newSignInEnv(t)
	claims := jwt.MapClaims{"sub": "s1", "email": "a@example.test", "email_verified": true}
	code, tok := e.sso(claims)
	if code != http.StatusOK || e.do("GET", "/auth/me", tok, "", "").Code != http.StatusOK {
		t.Fatalf("active user: callback = %d", code)
	}
	u, _ := e.q.GetUserBySsoSubject(context.Background(), "s1")
	e.q.setActive(u.ID, false)
	if got := e.do("GET", "/auth/me", tok, "", "").Code; got != http.StatusUnauthorized {
		t.Errorf("open session = %d, want 401", got)
	}
	if code, tok := e.sso(claims); code != http.StatusForbidden || tok != "" {
		t.Errorf("new SSO sign-in = %d, want 403", code)
	}
	if e.q.failures("auth.oidc_login", reasonAccountInactive) != 1 {
		t.Error("refusal not audited")
	}
	// A pre-created account that is disabled must not be linked either.
	p := e.q.add(dbq.User{Email: "pre@example.test"})
	if code, _ := e.sso(jwt.MapClaims{"sub": "s2", "email": p.Email, "email_verified": true}); code != http.StatusForbidden || e.q.users[p.ID].SsoSubject != nil {
		t.Errorf("disabled pre-created account: %d", code)
	}
	delete(e.q.users, u.ID)
	if got := e.do("GET", "/auth/me", tok, "", "").Code; got != http.StatusUnauthorized {
		t.Errorf("deleted user's session = %d, want 401", got)
	}
}

func TestVerifying_UserQueryErrorFailsClosed(t *testing.T) {
	secret := []byte("s")
	h := Verifying(nopLogger(), &fakeQ{userErr: errors.New("db down")}, VerifierConfig{PrimarySecret: secret})(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("handler ran") }))
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("Authorization", "Bearer "+mintJWT(t, secret, uuid.New(), "j", time.Now().Add(time.Minute), nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("got %d, want 503", rec.Code)
	}
}

func TestSSO_IgnoresRolesFromOtherSources(t *testing.T) {
	e := newSignInEnv(t)
	code, tok := e.sso(jwt.MapClaims{
		"sub": "s", "email": "a@example.test",
		"realm_access":    map[string]any{"roles": []string{"realm-role"}},
		"resource_access": map[string]any{"dcim-spa": map[string]any{"roles": []string{"client-role"}}, "other-app": map[string]any{"roles": []string{"dcim-admin"}}},
		"groups":          []string{"dcim-admin"},
	})
	if code != http.StatusOK {
		t.Fatal(code)
	}
	if got := e.do("GET", "/auth/me", tok, "", "").Code; got != http.StatusOK {
		t.Fatalf("/auth/me = %d", got)
	}
	if want := []string{"client-role", "realm-role"}; !slices.Equal(e.q.gotIdpRoles, want) {
		t.Errorf("roles = %v, want %v", e.q.gotIdpRoles, want)
	}
}

func TestLogin_LimitsGuessesAndAudits(t *testing.T) {
	e := newSignInEnv(t)
	const email, pw, attacker, owner = "a@example.test", "correct-horse", "192.0.2.1:1000", "192.0.2.2:1000"
	u := e.q.add(dbq.User{Email: email, IsActive: true, PasswordHash: passwordHash(t, pw)})
	for i := range loginMaxPerSource {
		if got := e.login(email, "wrong", attacker).Code; got != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d, want 401", i+1, got)
		}
	}
	for range 3 { // even the right password, so a guess can't be confirmed
		rec := e.login(email, pw, attacker)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
			t.Fatalf("over the limit = %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
		}
	}
	if got := e.login(email, pw, owner).Code; got != http.StatusOK {
		t.Errorf("owner from another address = %d, want 200", got)
	}
	if got := e.login(email, pw, attacker).Code; got != http.StatusTooManyRequests {
		t.Errorf("the owner's sign-in reset the attacker's limit: %d", got)
	}
	if n := e.q.failures("auth.login", "wrong_password"); n != loginMaxPerSource {
		t.Errorf("wrong_password rows = %d, want %d", n, loginMaxPerSource)
	}
	if n := e.q.failures("auth.login", "too_many_attempts"); n != 1 {
		t.Errorf("too_many_attempts rows = %d, want 1", n)
	}
	row := e.q.audit[0]
	if row.ActorIP == nil || *row.ActorIP != "192.0.2.1" || row.ActorUserID != nil || row.TargetID == nil || *row.TargetID != u.ID.String() {
		t.Errorf("audit row = %+v", row)
	}

	e.login("hunter2-typed-in-the-wrong-box", "x", "192.0.2.3:1")
	if e.q.failures("auth.login", "unknown_account") != 1 {
		t.Error("unknown account not audited")
	}
	for _, a := range e.q.audit {
		if strings.Contains(string(a.MetadataJson), "hunter2") {
			t.Error("typed address leaked to the audit log")
		}
	}
}

func TestLogin_FailureAuditIsBounded(t *testing.T) {
	e := newSignInEnv(t)
	for range 100 {
		e.login("nobody@example.test", "x", "192.0.2.1:1")
	}
	if n := len(e.q.audit); n == 0 || n > 40 {
		t.Errorf("100 failures wrote %d rows", n)
	}
}

func TestLogin_Disabled(t *testing.T) {
	e := newSignInEnv(t)
	e.h.LocalLoginDisabled = true
	e.q.add(dbq.User{Email: "a@example.test", IsActive: true, PasswordHash: passwordHash(t, "correct-horse")})
	if got := e.login("a@example.test", "correct-horse", "").Code; got != http.StatusForbidden {
		t.Errorf("got %d, want 403", got)
	}
}

func TestLoginLimiter_AccountCeilingAndWindow(t *testing.T) {
	var l loginLimiter
	id, now := uuid.New(), time.Now()
	allowed := 0
	for i := range 500 { // another source address every time
		if ok, _, _ := l.begin(id, string(rune('a'+i)), now); ok {
			allowed++
		}
	}
	if allowed != loginMaxPerAccount {
		t.Errorf("allowed %d guesses, want %d", allowed, loginMaxPerAccount)
	}
	if ok, _, _ := l.begin(uuid.New(), "a", now); !ok {
		t.Error("another account was limited too")
	}
	if ok, _, _ := l.begin(id, "a", now.Add(loginWindow)); !ok {
		t.Error("still limited after the window")
	}
}

// The token issued by an SSO sign-in, and the one a refresh replaces it
// with, both carry the mapping's limit.
func TestSSO_MappingScopeLimitsSession(t *testing.T) {
	const code = "inventory:sites:read"
	e := newSignInEnv(t)
	site := uuid.New()
	e.q.idpRows = []dbq.GetIdpRoleScopedCapabilitiesRow{{Code: code, ScopeType: "site", TargetID: site.String()}}

	status, tok := e.sso(jwt.MapClaims{"sub": "s", "email": "a@example.test", "roles": []string{"r"}})
	if status != http.StatusOK {
		t.Fatalf("callback = %d", status)
	}
	for id, u := range e.q.users {
		u.IdpRefreshToken = ptr("idp-refresh-token")
		e.q.users[id] = u
	}
	rec := e.do("POST", "/auth/refresh", tok, "", "")
	var refreshed tokenOut
	if err := json.Unmarshal(rec.Body.Bytes(), &refreshed); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("refresh = %d %s", rec.Code, rec.Body)
	}
	for name, tok := range map[string]string{"callback": tok, "refresh": refreshed.AccessToken} {
		var s *Scope
		h := Verifying(nopLogger(), e.q, VerifierConfig{PrimarySecret: e.h.Mint.Secret})(
			http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				p, _ := From(r.Context())
				s = FindScope(p, code)
			}))
		req := httptest.NewRequest("GET", "/x", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		h.ServeHTTP(httptest.NewRecorder(), req)
		if s == nil || s.IsGlobal || len(s.SiteIDs) != 1 {
			t.Fatalf("%s: scope = %+v, want one site", name, s)
		}
		if _, ok := s.SiteIDs[site]; !ok {
			t.Errorf("%s: scope = %+v, want site %s", name, s, site)
		}
	}
}

// The proxy in front of otter-go appends the address it saw. What a client
// writes in forwarding headers neither earns it more guesses nor reaches
// the audit log, and clients behind one proxy do not share a limit.
func TestLogin_SourceAddressBehindProxy(t *testing.T) {
	const email, pw = "a@example.test", "correct-horse"
	for _, trusted := range []string{"", "10.0.0.0/8"} {
		t.Run("trusted="+trusted, func(t *testing.T) {
			e := newSignInEnv(t)
			mw, err := clientip.New(trusted)
			if err != nil {
				t.Fatal(err)
			}
			e.r = mw(e.r)
			e.q.add(dbq.User{Email: email, IsActive: true, PasswordHash: passwordHash(t, pw)})
			login := func(client, password string, i int) int {
				body, _ := json.Marshal(loginReq{Email: email, Password: password})
				req := httptest.NewRequest("POST", "/auth/login", strings.NewReader(string(body)))
				claimed := fmt.Sprintf("203.0.113.%d", i)
				req.Header.Set("True-Client-IP", claimed)
				req.Header.Set("X-Real-IP", claimed)
				req.Header.Set("X-Forwarded-For", claimed+", "+client)
				req.RemoteAddr = "10.0.0.9:1000"
				rec := httptest.NewRecorder()
				e.r.ServeHTTP(rec, req)
				return rec.Code
			}
			allowed := 0
			for i := range 3 * loginMaxPerSource {
				if login("198.51.100.7", "wrong", i) == http.StatusUnauthorized {
					allowed++
				}
			}
			if allowed != loginMaxPerSource {
				t.Errorf("%d guesses from one client, want %d", allowed, loginMaxPerSource)
			}
			if got := login("198.51.100.8", pw, 1); got != http.StatusOK {
				t.Errorf("another client behind the same proxy = %d, want 200", got)
			}
			rows := 0
			for _, a := range e.q.audit {
				if a.Success {
					continue
				}
				rows++
				if a.ActorIP == nil || *a.ActorIP != "198.51.100.7" {
					t.Errorf("audit row with address %v, want 198.51.100.7", a.ActorIP)
				}
			}
			if rows != loginMaxPerSource+1 { // and one too_many_attempts
				t.Errorf("%d failure rows, want %d", rows, loginMaxPerSource+1)
			}
		})
	}
}
