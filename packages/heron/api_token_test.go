package main

import (
	"testing"
	"time"
)

func TestAPITokenCheck(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Second), now.Add(time.Hour)
	ingest := []byte(`["collectors:ingest:write"]`)

	cases := []struct {
		name string
		tok  apiToken
		want string
	}{
		{"no expiry", apiToken{permsJSON: ingest, ownerActive: true}, ""},
		{"expires later", apiToken{permsJSON: ingest, expiresAt: &future, ownerActive: true}, ""},
		{"wildcard", apiToken{permsJSON: []byte(`["*"]`), ownerActive: true}, ""},
		{"expired", apiToken{permsJSON: ingest, expiresAt: &past, ownerActive: true}, "token expired"},
		{"owner disabled", apiToken{permsJSON: ingest, expiresAt: &future}, "token owner disabled"},
		{"revoked", apiToken{permsJSON: ingest, revoked: true, ownerActive: true}, "token revoked"},
		{"other capability", apiToken{permsJSON: []byte(`["sites:site:read"]`), ownerActive: true}, "missing capability collectors:ingest:write"},
		{"malformed codes", apiToken{permsJSON: []byte(`{}`), ownerActive: true}, "token perms malformed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ""
			if err := tc.tok.check(now); err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Errorf("check() = %q, want %q", got, tc.want)
			}
		})
	}
}
