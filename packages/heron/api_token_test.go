package main

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestAPITokenCheckValid(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Second), now.Add(time.Hour)
	cases := []struct {
		name string
		tok  apiToken
		want string
	}{
		{"no expiry", apiToken{ownerActive: true}, ""},
		{"expires later", apiToken{expiresAt: &future, ownerActive: true}, ""},
		{"expired", apiToken{expiresAt: &past, ownerActive: true}, "token expired"},
		{"owner disabled", apiToken{expiresAt: &future}, "token owner disabled"},
		{"revoked", apiToken{revoked: true, ownerActive: true}, "token revoked"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := errText(tc.tok.checkValid(now)); got != tc.want {
				t.Errorf("checkValid() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAPITokenCheckCapability(t *testing.T) {
	const missing = "missing capability " + requiredCap
	const lost = "token owner no longer holds " + requiredCap
	cases := []struct {
		name, perms string
		owner       []string
		want        string
	}{
		{"both exact", `["collectors:ingest:write"]`, []string{requiredCap}, ""},
		{"owner has everything", `["collectors:ingest:write"]`, []string{"*"}, ""},
		{"owner wildcard", `["collectors:ingest:write"]`, []string{"collectors:*:*"}, ""},
		{"both everything", `["*"]`, []string{"*"}, ""},
		{"owner has no roles", `["collectors:ingest:write"]`, nil, lost},
		{"owner has other roles", `["collectors:ingest:write"]`, []string{"sites:site:read"}, lost},
		// otter-go drops a token code broader than what the owner holds.
		{"token broader than owner", `["*"]`, []string{requiredCap}, lost},
		{"not on token", `["sites:site:read"]`, []string{"*"}, missing},
		{"malformed codes", `{}`, []string{"*"}, "token perms malformed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var grants []ownerGrant
			for _, c := range tc.owner {
				grants = append(grants, ownerGrant{code: c})
			}
			got := errText(apiToken{permsJSON: []byte(tc.perms)}.checkCapability(grants))
			if got != tc.want {
				t.Errorf("checkCapability() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIngestScope(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	region := "region"
	limited := func(code, kind, target string) ownerGrant {
		return ownerGrant{code: code, scopeType: &kind, targetID: &target}
	}
	cases := []struct {
		name   string
		grants []ownerGrant
		want   siteScope
	}{
		{"no limit", []ownerGrant{{code: requiredCap}}, siteScope{global: true}},
		{"one of each", []ownerGrant{
			limited(requiredCap, "site", a.String()),
			limited(requiredCap, "region", a.String()),
			limited(requiredCap, "site_group", b.String()),
			limited(requiredCap, "organization", b.String()),
		}, siteScope{sites: []uuid.UUID{a}, regions: []uuid.UUID{a}, groups: []uuid.UUID{b}, orgs: []uuid.UUID{b}}},
		{"exact grant beats everything", []ownerGrant{
			{code: "*"}, limited(requiredCap, "site", a.String()),
		}, siteScope{sites: []uuid.UUID{a}}},
		{"everything beats wildcard", []ownerGrant{
			{code: "collectors:*:*"}, limited("*", "site", a.String()),
		}, siteScope{sites: []uuid.UUID{a}}},
		{"wildcards combine", []ownerGrant{
			limited("collectors:*:*", "site", a.String()), limited("collectors:ingest:*", "site", b.String()),
		}, siteScope{sites: []uuid.UUID{a, b}}},
		{"unrelated grant ignored", []ownerGrant{
			{code: "sites:site:read"}, limited(requiredCap, "site", a.String()),
		}, siteScope{sites: []uuid.UUID{a}}},
		{"limit that selects no site", []ownerGrant{limited(requiredCap, "enclave", "NIPR")}, siteScope{}},
		{"bad ID", []ownerGrant{limited(requiredCap, "site", "nope")}, siteScope{}},
		// A limit without a target gives nothing, and hides no other grant.
		{"no target", []ownerGrant{limited(requiredCap, "site", ""), {code: requiredCap, scopeType: &region}}, siteScope{}},
		{"global needs no target", []ownerGrant{limited(requiredCap, "global", "")}, siteScope{global: true}},
		{"no target beside a valid limit", []ownerGrant{
			limited(requiredCap, "site", ""), limited(requiredCap, "site", a.String()),
		}, siteScope{sites: []uuid.UUID{a}}},
		{"no target beside everything", []ownerGrant{
			{code: "*"}, limited(requiredCap, "site", ""),
		}, siteScope{global: true}},
		{"exact enclave limit still beats everything", []ownerGrant{
			{code: "*"}, limited(requiredCap, "enclave", "NIPR"),
		}, siteScope{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ingestScope(tc.grants); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ingestScope() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLookupError(t *testing.T) {
	if err := lookupError(pgx.ErrNoRows, "token not found"); errors.Is(err, errAuthLookup) || err.Error() != "token not found" {
		t.Errorf("missing row: got %v", err)
	}
	if err := lookupError(errors.New("connection refused"), "token not found"); !errors.Is(err, errAuthLookup) {
		t.Errorf("database failure: got %v, want errAuthLookup", err)
	}
}
