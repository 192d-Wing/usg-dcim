package auth

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
)

// errEmailTaken: the IdP email belongs to an account this identity may
// not be linked to.
var errEmailTaken = errors.New("email belongs to another account")

// upsertOidcUser finds or creates the account for a verified id_token:
//  1. By sso_subject, the stable identifier across email changes.
//  2. By email, but only to claim an account that an administrator
//     created ahead of time: the IdP must assert the email is verified,
//     and the account must have no local password and no other identity.
//     Anything looser lets whoever can set that email at the IdP take
//     over the account and its roles.
//  3. Otherwise insert.
//
// The returned user is set alongside errInactiveUser and errEmailTaken so
// the refusal can be attributed in the audit log.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-2 (Account Management) — disabled accounts are refused and not updated
// - NIST 800-53: IA-4 / IA-8 (Identifier Management / Non-Organizational Users) — identity bound to IdP sub, not to an unverified email
func upsertOidcUser(ctx context.Context, q Querier, sub, email, name string, emailVerified bool) (dbq.User, error) {
	var namePtr *string
	if name != "" {
		namePtr = &name
	}
	u, err := q.GetUserBySsoSubject(ctx, sub)
	if errors.Is(err, pgx.ErrNoRows) {
		u, err = q.GetUserByEmail(ctx, email)
		if errors.Is(err, pgx.ErrNoRows) {
			return q.CreateOidcUser(ctx, dbq.CreateOidcUserParams{
				Email: email, DisplayName: namePtr, SsoSubject: &sub,
			})
		}
		if err == nil && (!emailVerified || u.PasswordHash != nil || (u.SsoSubject != nil && *u.SsoSubject != "")) {
			return u, errEmailTaken
		}
	}
	if err != nil {
		return dbq.User{}, err
	}
	if !u.IsActive {
		return u, errInactiveUser
	}
	return q.UpdateOidcUserOnLogin(ctx, dbq.UpdateOidcUserOnLoginParams{
		ID: u.ID, SsoSubject: &sub, DisplayName: namePtr,
	})
}
