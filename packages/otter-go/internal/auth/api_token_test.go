// Tests for API-token capability validation (UX-debt batch): a
// wildcard admin can issue granular tokens, non-wildcard callers still
// can't escalate, and malformed codes 400 instead of being persisted.
package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
)

func TestValidTokenCapability(t *testing.T) {
	valid := []string{
		"*",                    // bare global wildcard
		"inventory:sites:read", // catalog shape
		"admin:api-tokens:create",
		"power:control", // two-segment specialty
		"dns:*:read",    // wildcard segment
		"inventory:sites:*",
	}
	for _, c := range valid {
		if !validTokenCapability(c) {
			t.Errorf("validTokenCapability(%q) = false, want true", c)
		}
	}
	invalid := []string{
		"",
		"inventory",             // one segment, not the bare *
		"a:b:c:d",               // too many segments
		"Inventory:Sites:Read",  // uppercase
		"inventory:sites:",      // trailing empty segment
		":sites:read",           // leading empty segment
		"inventory sites read",  // no colons
		"inventory:site s:read", // embedded space
		"dcim_x9",               // token plaintext, not a cap
	}
	for _, c := range invalid {
		if validTokenCapability(c) {
			t.Errorf("validTokenCapability(%q) = true, want false", c)
		}
	}
}

// captureCreateFakeQ records the CreateApiTokenParams the handler
// persists so tests can assert the stored permission_codes.
type captureCreateFakeQ struct {
	fakeQ
	got *dbq.CreateApiTokenParams
}

func (f *captureCreateFakeQ) CreateApiToken(_ context.Context, arg dbq.CreateApiTokenParams) (dbq.ApiToken, error) {
	f.got = &arg
	return dbq.ApiToken{
		ID: uuid.New(), Name: arg.Name, OwnerUserID: arg.OwnerUserID,
		TokenHash: arg.TokenHash, PermissionCodes: arg.PermissionCodes,
		ScopeJson: arg.ScopeJson, ExpiresAt: arg.ExpiresAt,
	}, nil
}

func issueAs(t *testing.T, q Querier, caps []string, req tokenIssueReq) *httptest.ResponseRecorder {
	t.Helper()
	h := &Handler{Q: q, Mint: MintConfig{Secret: []byte("s"), TTLSecond: 60}}
	r := chi.NewRouter()
	h.Mount(r)
	body, _ := json.Marshal(req)
	rec := httptest.NewRecorder()
	httpReq := httptest.NewRequest("POST", "/auth/tokens", bytes.NewReader(body))
	withPrincipal(r, Principal{Subject: uuid.New(), Capabilities: caps}).ServeHTTP(rec, httpReq)
	return rec
}

// A `*` holder's literal capability list contains no concrete codes,
// but they must still be able to issue a granular token (that was the
// whole UX-debt item) — including delegating `*` itself.
func TestIssueToken_WildcardIssuerCanGrantGranularAndStar(t *testing.T) {
	q := &captureCreateFakeQ{}
	want := []string{"inventory:sites:read", "dns:zones:read", "power:control", "*"}
	rec := issueAs(t, q, []string{"*"}, tokenIssueReq{Name: "granular", PermissionCodes: want})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if q.got == nil {
		t.Fatal("CreateApiToken never called")
	}
	var stored []string
	if err := json.Unmarshal(q.got.PermissionCodes, &stored); err != nil {
		t.Fatalf("stored permission_codes not JSON: %v", err)
	}
	if len(stored) != len(want) {
		t.Fatalf("stored %v, want %v", stored, want)
	}
	for i := range want {
		if stored[i] != want[i] {
			t.Errorf("stored[%d] = %q, want %q", i, stored[i], want[i])
		}
	}
}

// Non-wildcard callers keep the old behavior: a code their held caps
// don't grant is a 403, even when well-formed.
func TestIssueToken_NonWildcardStillRefusedForeignCaps(t *testing.T) {
	q := &captureCreateFakeQ{}
	rec := issueAs(t, q,
		[]string{"admin:api-tokens:create", "dns:zones:read"},
		tokenIssueReq{Name: "escalate", PermissionCodes: []string{"dns:zones:read", "inventory:sites:delete"}})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if q.got != nil {
		t.Error("CreateApiToken called despite escalation refusal")
	}
}

// Non-wildcard callers also can't request `*` itself.
func TestIssueToken_NonWildcardCannotGrantStar(t *testing.T) {
	rec := issueAs(t, &captureCreateFakeQ{},
		[]string{"admin:api-tokens:create"},
		tokenIssueReq{Name: "star", PermissionCodes: []string{"*"}})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

// Malformed codes 400 — even for a `*` holder, who would otherwise
// pass HasCapability for any string and persist the typo.
func TestIssueToken_MalformedCode400(t *testing.T) {
	for _, bad := range []string{"Inventory:Sites:Read", "a:b:c:d", "inventory", "inventory:sites:", ""} {
		q := &captureCreateFakeQ{}
		rec := issueAs(t, q, []string{"*"},
			tokenIssueReq{Name: "typo", PermissionCodes: []string{"dns:zones:read", bad}})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("code %q: status = %d (%s), want 400", bad, rec.Code, rec.Body.String())
		}
		if q.got != nil {
			t.Errorf("code %q: CreateApiToken called despite malformed code", bad)
		}
	}
}

// A scope_json would be stored but never applied, so the token would look
// narrower than it is.
func TestIssueToken_ScopeJsonRefused(t *testing.T) {
	for body, want := range map[string]int{
		``:                                 http.StatusOK,
		`,"scope_json":null`:               http.StatusOK,
		`,"scope_json":{}`:                 http.StatusOK,
		`,"scope_json":{"site":["x"]}`:     http.StatusBadRequest,
		`,"scope_json":{"site":null}`:      http.StatusBadRequest,
		`,"scope_json":[{"site_ids":"x"}]`: http.StatusBadRequest,
		`,"scope_json":"site"`:             http.StatusBadRequest,
		`,"scope_json":false`:              http.StatusBadRequest,
	} {
		q := &captureCreateFakeQ{}
		r := chi.NewRouter()
		(&Handler{Q: q}).Mount(r)
		rec := httptest.NewRecorder()
		withPrincipal(r, Principal{Subject: uuid.New(), Capabilities: []string{"*"}}).ServeHTTP(rec,
			httptest.NewRequest("POST", "/auth/tokens", strings.NewReader(`{"name":"n","permission_codes":["dns:zones:read"]`+body+`}`)))
		if rec.Code != want || (q.got != nil) != (want == http.StatusOK) {
			t.Errorf("%s: %d %s, stored %v; want %d", body, rec.Code, rec.Body, q.got != nil, want)
		}
		if q.got != nil && string(q.got.ScopeJson) != "{}" {
			t.Errorf("%s: stored %s, want {}", body, q.got.ScopeJson)
		}
	}
}

// scopedTokenQ is an API-token lookup whose owner has fixed ABAC scope
// rows, or a scope query that fails.
type scopedTokenQ struct {
	apiBearerFakeQ
	scopeRows []dbq.GetUserScopedCapabilitiesRow
	scopeErr  error
}

func (q *scopedTokenQ) GetUserScopedCapabilities(context.Context, uuid.UUID) ([]dbq.GetUserScopedCapabilitiesRow, error) {
	return q.scopeRows, q.scopeErr
}

// A token must reach no further than its owner: a site-limited owner's
// token stays on that site, including when the role grants the cap via
// a wildcard, and a failed scope lookup rejects the token.
func TestApiTokenBearer_InheritsOwnerScope(t *testing.T) {
	const code = "inventory:assets:read"
	siteID := uuid.New()
	scopeType, target := "site", siteID.String()
	for _, tc := range []struct {
		name       string
		ownerCap   string
		scopeType  *string
		scopeErr   error
		wantStatus int
		wantGlobal bool
	}{
		{"site-limited owner", code, &scopeType, nil, http.StatusOK, false},
		{"site-limited wildcard role", "inventory:*:read", &scopeType, nil, http.StatusOK, false},
		{"site-limited star role", "*", &scopeType, nil, http.StatusOK, false},
		{"unrestricted owner", code, nil, nil, http.StatusOK, true},
		{"scope query error", code, &scopeType, errors.New("db down"), http.StatusUnauthorized, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uid := uuid.New()
			raw, digest, _ := generateAPIToken()
			q := &scopedTokenQ{
				apiBearerFakeQ: apiBearerFakeQ{
					fakeQ: fakeQ{user: dbq.User{ID: uid, IsActive: true}, userCaps: []string{tc.ownerCap}},
					row: dbq.ApiToken{
						ID: uuid.New(), OwnerUserID: uid, TokenHash: digest,
						PermissionCodes: json.RawMessage(`["` + code + `"]`),
					},
				},
				scopeRows: []dbq.GetUserScopedCapabilitiesRow{{Code: tc.ownerCap, ScopeType: tc.scopeType, TargetID: &target}},
				scopeErr:  tc.scopeErr,
			}
			var got *Principal
			h := Verifying(nopLogger(), q, VerifierConfig{PrimarySecret: []byte("s")})(
				http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					p, _ := From(r.Context())
					got = &p
				}))
			req := httptest.NewRequest("GET", "/x", nil)
			req.Header.Set("Authorization", "Bearer "+raw)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if tc.wantStatus != http.StatusOK {
				if got != nil {
					t.Error("handler ran for a rejected token")
				}
				return
			}
			s := FindScope(*got, code)
			if s == nil || s.IsGlobal != tc.wantGlobal {
				t.Fatalf("scope = %+v, want global=%v", s, tc.wantGlobal)
			}
			if tc.wantGlobal {
				return
			}
			if _, ok := s.SiteIDs[siteID]; !ok || len(s.SiteIDs) != 1 {
				t.Errorf("scope = %+v, want only site %s", s, siteID)
			}
		})
	}
}
