package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/localpw"
)

const (
	bootstrapAdminCmd = "bootstrap-admin"
	adminRoleName     = "EnterpriseAdmin"
	// bootstrapActor is the audit actor: no DCIM user exists yet.
	bootstrapActor = "otter-go-migrate:bootstrap-admin"
	// bootstrapLockKey serializes concurrent runs ("dcimboot").
	bootstrapLockKey = 0x6463696d626f6f74
)

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	if strings.TrimSpace(v) == "" {
		return errors.New("must not be empty")
	}
	*s = append(*s, v)
	return nil
}

type bootstrapAdminOptions struct {
	IdpRoles   stringList
	LocalEmail string
}

// runBootstrapAdmin gives an install its first administrator: the
// EnterpriseAdmin role (`["*"]`), plus the SSO mappings and/or the
// local account the operator named.
//
// It only ever adds rows. If a row it needs already exists with a
// different meaning it changes nothing and returns an error, so it can
// neither widen an existing role nor take over an existing account.
// Everything happens in one transaction, each added row is audited, and
// a repeat run is a no-op.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-2 (Account Management) — first administrator is an explicit operator action
// - NIST 800-53: AU-2 (Event Logging) — every row added is recorded in audit_log
// - NIST 800-53: IA-5 (Authenticator Management) — no default password; policy enforced; never logged
func runBootstrapAdmin(ctx context.Context, dsn string, opts bootstrapAdminOptions, stdin io.Reader, log *slog.Logger) error {
	if len(opts.IdpRoles) == 0 && opts.LocalEmail == "" {
		return errors.New("nothing to do: pass -idp-role and/or -local-email")
	}
	if opts.LocalEmail != "" && !strings.Contains(opts.LocalEmail, "@") {
		return errors.New("-local-email is not an email address")
	}

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(bootstrapLockKey)); err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	var migrated bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('oidc_role_mappings') IS NOT NULL`).Scan(&migrated); err != nil {
		return err
	}
	if !migrated {
		return errors.New("the schema is missing: run `otter-go-migrate -cmd up` first")
	}

	b := &adminBootstrap{tx: tx, q: dbq.New(tx), log: log}
	role, err := b.ensureRole(ctx)
	if err != nil {
		return err
	}
	for _, idpRole := range opts.IdpRoles {
		if err := b.ensureMapping(ctx, idpRole, role); err != nil {
			return err
		}
	}
	if opts.LocalEmail != "" {
		if err := b.ensureLocalAdmin(ctx, opts.LocalEmail, role, stdin); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	log.Info("bootstrap_admin_complete", "rows_added", b.added)
	return nil
}

type adminBootstrap struct {
	tx    pgx.Tx
	q     *dbq.Queries
	log   *slog.Logger
	added int
}

// record audits and logs one added row, inside the transaction: if the
// audit row can't be written, the grant isn't made either.
func (b *adminBootstrap) record(ctx context.Context, action, targetType, targetID string, meta map[string]any) error {
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	actor := bootstrapActor
	if err := b.q.InsertAuditLog(ctx, dbq.InsertAuditLogParams{
		ActorLabel: &actor, Action: action, TargetType: &targetType, TargetID: &targetID,
		Success: true, MetadataJson: metaJSON,
	}); err != nil {
		return fmt.Errorf("audit %s: %w", action, err)
	}
	b.added++
	b.log.Info("bootstrap_admin_added", "action", action, "target_id", targetID, "detail", meta)
	return nil
}

func (b *adminBootstrap) ensureRole(ctx context.Context) (dbq.Role, error) {
	role, err := b.q.GetAdminRoleByName(ctx, adminRoleName)
	if err == nil {
		var codes []string
		if err := json.Unmarshal(role.PermissionCodes, &codes); err != nil {
			return dbq.Role{}, fmt.Errorf("role %s: read permission_codes: %w", adminRoleName, err)
		}
		if !slices.Contains(codes, "*") {
			return dbq.Role{}, fmt.Errorf("role %s already exists without the %q capability; nothing was changed", adminRoleName, "*")
		}
		return role, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return dbq.Role{}, fmt.Errorf("look up role: %w", err)
	}
	// Raw SQL because the API's CreateAdminRole can only make
	// non-system roles. is_system stops the API editing or deleting it.
	if _, err := b.tx.Exec(ctx, `
		INSERT INTO roles (id, name, description, permission_codes, is_system)
		VALUES (gen_random_uuid(), $1, 'Full administrative access', '["*"]', TRUE)`,
		adminRoleName); err != nil {
		return dbq.Role{}, fmt.Errorf("create role: %w", err)
	}
	if role, err = b.q.GetAdminRoleByName(ctx, adminRoleName); err != nil {
		return dbq.Role{}, fmt.Errorf("read back role: %w", err)
	}
	return role, b.record(ctx, "role.create", "role", role.ID.String(), map[string]any{"name": adminRoleName})
}

func (b *adminBootstrap) ensureMapping(ctx context.Context, idpRole string, role dbq.Role) error {
	m, err := b.q.GetOidcRoleMappingByIdpRole(ctx, idpRole)
	if err == nil {
		if m.DcimRoleID != role.ID || m.ScopeDimension != nil {
			return fmt.Errorf("identity provider role %q already has a different mapping; nothing was changed", idpRole)
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("look up mapping: %w", err)
	}
	desc := "Added by otter-go-migrate -cmd " + bootstrapAdminCmd
	m, err = b.q.CreateOidcRoleMapping(ctx, dbq.CreateOidcRoleMappingParams{
		IdpRole: idpRole, ClaimSource: "keycloak", DcimRoleID: role.ID, Description: &desc,
	})
	if err != nil {
		return fmt.Errorf("create mapping: %w", err)
	}
	return b.record(ctx, "oidc_role_mapping.create", "oidc_role_mapping", m.ID.String(),
		map[string]any{"idp_role": idpRole, "role": adminRoleName})
}

func (b *adminBootstrap) ensureLocalAdmin(ctx context.Context, email string, role dbq.Role, stdin io.Reader) error {
	u, err := b.q.GetUserByEmail(ctx, email)
	if err == nil {
		// Existing accounts are never promoted, re-enabled or given a
		// new password: someone else may control the login.
		ok, err := b.isLocalAdmin(ctx, u, role)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("user %s already exists but is not an active local %s; nothing was changed", email, adminRoleName)
		}
		b.log.Info("bootstrap_admin_user_exists", "email", email, "msg", "password left unchanged")
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("look up user: %w", err)
	}

	password, err := readPassword(stdin)
	if err != nil {
		return err
	}
	hash, err := localpw.Hash(password)
	if err != nil {
		return err
	}
	name := "Local administrator"
	created, err := b.q.CreateAdminUser(ctx, dbq.CreateAdminUserParams{Email: email, DisplayName: &name, IsActive: true})
	if err != nil {
		return fmt.Errorf("create user: %w", err)
	}
	if _, err := b.q.SetUserPasswordHash(ctx, dbq.SetUserPasswordHashParams{PasswordHash: hash, ID: created.ID}); err != nil {
		return fmt.Errorf("set password: %w", err)
	}
	if err := b.record(ctx, "user.create", "user", created.ID.String(), map[string]any{"email": email}); err != nil {
		return err
	}
	ur, err := b.q.CreateUserRole(ctx, dbq.CreateUserRoleParams{UserID: created.ID, RoleID: role.ID})
	if err != nil {
		return fmt.Errorf("assign role: %w", err)
	}
	return b.record(ctx, "role_assignment.create", "user_role", ur.ID.String(),
		map[string]any{"user_id": created.ID, "role": adminRoleName})
}

// isLocalAdmin reports whether u can already sign in with a password
// and holds the role without a scope limit.
func (b *adminBootstrap) isLocalAdmin(ctx context.Context, u dbq.User, role dbq.Role) (bool, error) {
	if !u.IsActive || u.PasswordHash == nil {
		return false, nil
	}
	ur, err := b.q.FindUserRoleByUserAndRole(ctx, dbq.FindUserRoleByUserAndRoleParams{UserID: u.ID, RoleID: role.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look up assignment: %w", err)
	}
	scopes, err := b.q.ListRoleScopesByAssignment(ctx, ur.ID)
	if err != nil {
		return false, fmt.Errorf("look up scopes: %w", err)
	}
	return len(scopes) == 0, nil
}

// readPassword takes the password from a pipe or file, never from a
// flag (visible in `ps` and shell history) or a terminal (would echo).
func readPassword(r io.Reader) (string, error) {
	if f, ok := r.(*os.File); ok {
		if st, err := f.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			return "", errors.New("no password on stdin: pipe it in or redirect a file")
		}
	}
	raw, err := io.ReadAll(io.LimitReader(r, 4096))
	if err != nil {
		return "", fmt.Errorf("read password: %w", err)
	}
	// Strip the single line ending that echo and editors add.
	return strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r"), nil
}
