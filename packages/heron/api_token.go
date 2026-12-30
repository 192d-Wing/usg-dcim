package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// errAuthLookup marks a failed credential lookup, as opposed to a bad
// credential. It becomes a 503, so the collector retries.
var errAuthLookup = errors.New("authorization lookup failed")

// lookupError separates "no such row" from a database failure.
func lookupError(err error, notFound string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New(notFound)
	}
	return fmt.Errorf("%w: %w", errAuthLookup, err)
}

// apiToken is a stored dcim_ token with its owner's account state.
type apiToken struct {
	permsJSON   []byte
	revoked     bool
	expiresAt   *time.Time
	ownerActive bool
}

// ownerGrant is one capability from one of the owner's roles, with one of the
// limits on that role assignment. A nil scopeType means no limit.
type ownerGrant struct {
	code      string
	scopeType *string
	targetID  *string
}

// authorizeAPIToken resolves a dcim_ token to the sites it may write for.
func (s *server) authorizeAPIToken(ctx context.Context, digest string) (*siteScope, error) {
	var t apiToken
	var ownerID uuid.UUID
	err := s.pg.QueryRow(ctx, `
		SELECT t.permission_codes, t.revoked, t.expires_at, u.is_active, u.id
		FROM api_tokens t
		JOIN users u ON u.id = t.owner_user_id
		WHERE t.token_hash = $1`,
		digest,
	).Scan(&t.permsJSON, &t.revoked, &t.expiresAt, &t.ownerActive, &ownerID)
	if err != nil {
		return nil, lookupError(err, "token not found")
	}
	if err := t.checkValid(time.Now()); err != nil {
		return nil, err
	}
	grants, err := s.ownerGrants(ctx, ownerID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errAuthLookup, err)
	}
	if err := t.checkCapability(grants); err != nil {
		return nil, err
	}
	scope := ingestScope(grants)
	return &scope, nil
}

// ownerGrants is otter-go's GetUserScopedCapabilities.
func (s *server) ownerGrants(ctx context.Context, ownerID uuid.UUID) ([]ownerGrant, error) {
	rows, err := s.pg.Query(ctx, `
		SELECT jsonb_array_elements_text(r.permission_codes::jsonb), rs.scope_type::text, rs.target_id
		FROM user_roles ur
		JOIN roles r ON r.id = ur.role_id
		LEFT JOIN role_scopes rs ON rs.assignment_id = ur.id
		WHERE ur.user_id = $1`, ownerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ownerGrant, error) {
		var g ownerGrant
		err := row.Scan(&g.code, &g.scopeType, &g.targetID)
		return g, err
	})
}

// checkValid reports why the token is unusable, or nil. The rules here and in
// checkCapability match otter-go's apiTokenPrincipal; keep them in step.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-2 (Account Management) — disabling an account stops its tokens
// - NIST 800-53: IA-5 (Authenticator Management) — expired and revoked tokens are refused
func (t apiToken) checkValid(now time.Time) error {
	if t.revoked {
		return fmt.Errorf("token revoked")
	}
	if t.expiresAt != nil && t.expiresAt.Before(now) {
		return fmt.Errorf("token expired")
	}
	if !t.ownerActive {
		return fmt.Errorf("token owner disabled")
	}
	return nil
}

// checkCapability requires the ingest capability on the token, through a code
// the owner's current roles still grant.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-6 (Least Privilege) — a token never exceeds its owner's current roles
func (t apiToken) checkCapability(grants []ownerGrant) error {
	var codes []string
	if err := json.Unmarshal(t.permsJSON, &codes); err != nil {
		return fmt.Errorf("token perms malformed")
	}
	onToken := false
	for _, code := range codes {
		if !capabilityMatches(code, requiredCap) {
			continue
		}
		onToken = true
		for _, g := range grants {
			if capabilityMatches(g.code, code) {
				return nil
			}
		}
	}
	if onToken {
		return fmt.Errorf("token owner no longer holds %s", requiredCap)
	}
	return fmt.Errorf("missing capability %s", requiredCap)
}

// siteScope is the set of sites a token may write for. The zero value
// reaches no site.
type siteScope struct {
	global                       bool
	sites, regions, groups, orgs []uuid.UUID
}

// ingestScope is otter-go's FindScope for the ingest capability: an exact
// grant wins, then "*", then the union of the other matching wildcards.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-3 (Access Enforcement) — API tokens bounded by the owner's ABAC scope
func ingestScope(grants []ownerGrant) siteScope {
	for _, code := range []string{requiredCap, "*"} {
		if s, ok := scopeFor(grants, func(held string) bool { return held == code }); ok {
			return s
		}
	}
	s, _ := scopeFor(grants, func(held string) bool { return capabilityMatches(held, requiredCap) })
	return s
}

// scopeFor unions the limits of the grants whose code matches. ok is false
// when none of them can match anything.
func scopeFor(grants []ownerGrant, match func(string) bool) (s siteScope, ok bool) {
	for _, g := range grants {
		if match(g.code) {
			ok = s.add(g) || ok
		}
	}
	return s, ok
}

// add applies otter-go's scopeRowToDimension. Limits that cannot select a
// site (enclave, classification, fabric) add nothing. It reports false for a
// limit without a usable target, which matches nothing at all and so must not
// hide another grant.
func (s *siteScope) add(g ownerGrant) bool {
	if g.scopeType == nil || *g.scopeType == "" || *g.scopeType == "global" {
		s.global = true
		return true
	}
	if g.targetID == nil || *g.targetID == "" {
		return false
	}
	id, err := uuid.Parse(*g.targetID)
	if err != nil {
		// Labels are not IDs, and older organization limits hold a name.
		return *g.scopeType == "enclave" || *g.scopeType == "classification" || *g.scopeType == "organization"
	}
	switch *g.scopeType {
	case "site":
		s.sites = append(s.sites, id)
	case "region":
		s.regions = append(s.regions, id)
	case "site_group":
		s.groups = append(s.groups, id)
	case "organization":
		s.orgs = append(s.orgs, id)
	}
	return true
}

// refuseBatch reports why an API token may not send the batch, or "" if it
// may. A site-limited token must name a collector at its own site; otherwise
// it could write under another site's collector.
func (s *server) refuseBatch(ctx context.Context, sc *siteScope, b *batch) (string, error) {
	var inService, inScope bool
	err := s.pg.QueryRow(ctx, `
		SELECT c.enabled AND c.status <> 'decommissioned',
		       $3::bool OR (c.site_id = $1 AND EXISTS (
			SELECT 1 FROM sites s
			WHERE s.id = $1
			  AND (s.id = ANY($4::uuid[])
			    OR s.region_id = ANY($5::uuid[])
			    OR s.organization_id = ANY($6::uuid[])
			    OR EXISTS (SELECT 1 FROM site_group_memberships m
			               WHERE m.site_id = s.id AND m.group_id = ANY($7::uuid[])))))
		FROM collectors c
		WHERE c.id = $2`,
		b.SiteID, b.CollectorID, sc.global, sc.sites, sc.regions, sc.orgs, sc.groups,
	).Scan(&inService, &inScope)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !inScope:
		return "site_id is outside the token owner's scope, or collector_id is not at that site", nil
	case err != nil:
		return "", err
	case !inService:
		return "collector is disabled or decommissioned", nil
	}
	return "", nil
}
