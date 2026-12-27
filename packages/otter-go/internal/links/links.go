// Package links checks the far end of a reference. ABAC on the row being
// changed only covers one side of a link; without these checks a scoped
// caller can attach their own row to an item in another fabric or site.
package links

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
)

// lookup resolves an item id to its fabric_id or site_id.
type lookup func(context.Context, uuid.UUID) (uuid.UUID, error)

// SiteQ is what a site scope check needs from the caller's Querier.
type SiteQ interface {
	GetSiteRegionID(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	ListSiteGroupIDsForSite(ctx context.Context, siteID uuid.UUID) ([]uuid.UUID, error)
	GetSiteOrganizationID(ctx context.Context, id uuid.UUID) (*uuid.UUID, error)
}

// badLink is a link the request may not make for data reasons (400).
type badLink string

func (e badLink) Error() string { return string(e) }

// Fabric requires the linked item, when set, to be in fabricID. It
// applies to every caller: a cross-fabric link is never valid data. A
// missing item and one in another fabric give the same message, so the
// error doesn't confirm that an id exists elsewhere.
func Fabric(ctx context.Context, id *uuid.UUID, fabricID uuid.UUID, what string, fabricOf lookup) error {
	if id == nil {
		return nil
	}
	got, err := fabricOf(ctx, *id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err != nil || got != fabricID {
		return badLink(what + " not found in this fabric")
	}
	return nil
}

// Site requires the linked site, when set, to be one a scoped caller can
// see. capCode is the capability of the change itself: callers holding it
// globally are not restricted. readCap is the capability for reading the
// linked item; its scope decides, because a fabric-scoped capCode says
// nothing about sites.
func Site(ctx context.Context, q SiteQ, id *uuid.UUID, capCode, readCap string) error {
	return SiteOf(ctx, q, id, capCode, readCap, func(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
		return id, nil
	})
}

// SiteOf is Site for an item that belongs to a site, such as an asset.
func SiteOf(ctx context.Context, q SiteQ, id *uuid.UUID, capCode, readCap string, siteOf lookup) error {
	p, _ := auth.From(ctx)
	if s := auth.FindScope(p, capCode); id == nil || s == nil || s.IsGlobal {
		return nil
	}
	if !auth.HasCapability(p.Capabilities, readCap) {
		return auth.ErrOutsideScope
	}
	siteID, err := siteOf(ctx, *id)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.ErrOutsideScope
	}
	if err != nil {
		return err
	}
	return auth.EnforceSiteScope(ctx, q, p, siteID, readCap)
}

// Changed returns the new link only when it differs from the stored one.
// Edit forms send unchanged fields back, and a caller must be able to
// save a row whose existing site or asset they can't see.
func Changed(next, current *uuid.UUID) *uuid.UUID {
	if next != nil && current != nil && *next == *current {
		return nil
	}
	return next
}

// OK runs the results of link checks: it writes the response for the
// first error and reports whether the handler may continue.
func OK(w http.ResponseWriter, errs ...error) bool {
	for _, err := range errs {
		if err == nil {
			continue
		}
		var bad badLink
		if errors.As(err, &bad) {
			httpx.Error(w, http.StatusBadRequest, bad.Error())
			return false
		}
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return false
	}
	return true
}
