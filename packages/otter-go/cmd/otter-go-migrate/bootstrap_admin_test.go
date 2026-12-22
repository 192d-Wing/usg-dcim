package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pressly/goose/v3"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

func TestBootstrapAdminRejectsBadOptions(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	for name, opts := range map[string]bootstrapAdminOptions{
		"nothing requested": {},
		"bad email":         {LocalEmail: "admin"},
	} {
		// The DSN is unusable, so an error must come before connecting.
		err := runBootstrapAdmin(context.Background(), "postgres://127.0.0.1:1/none", opts, strings.NewReader(""), log)
		if err == nil || strings.Contains(err.Error(), "connect") {
			t.Errorf("%s: err = %v, want an option error", name, err)
		}
	}
	var l stringList
	if err := l.Set(" "); err == nil {
		t.Error("empty -idp-role accepted")
	}
}

func TestReadPassword(t *testing.T) {
	for in, want := range map[string]string{
		"secret": "secret", "secret\n": "secret", "secret\r\n": "secret",
		" keep spaces \n": " keep spaces ", "one\n\n": "one\n",
	} {
		if got, err := readPassword(strings.NewReader(in)); err != nil || got != want {
			t.Errorf("readPassword(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

// emptyDatabase creates a throwaway database on the server named by
// DCIM_PG_TEST_DSN (TimescaleDB, superuser) and drops it afterwards.
func emptyDatabase(t *testing.T) string {
	t.Helper()
	base := os.Getenv("DCIM_PG_TEST_DSN")
	if base == "" {
		t.Skip("DCIM_PG_TEST_DSN not set")
	}
	cfg, err := pgxpool.ParseConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	server, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	name := "bootstrap_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := server.Exec(context.Background(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := server.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	c := cfg.ConnConfig
	return fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s", c.Host, c.Port, c.User, c.Password, name)
}

func migrateUp(t *testing.T, dsn string) {
	t.Helper()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	goose.SetBaseFS(migrationsFS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpContext(context.Background(), db, "migrations"); err != nil {
		t.Fatal(err)
	}
}

// snapshot dumps every row the command may touch, timestamps included,
// so "changed nothing" can be compared exactly.
func snapshot(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var out strings.Builder
	for _, table := range []string{"roles", "users", "user_roles", "role_scopes", "oidc_role_mappings", "audit_log"} {
		var rows string
		if err := pool.QueryRow(context.Background(),
			"SELECT COALESCE(string_agg(x::text, E'\\n' ORDER BY x.id), '') FROM "+table+" x").Scan(&rows); err != nil {
			t.Fatal(err)
		}
		out.WriteString(table + ":\n" + rows + "\n")
	}
	return out.String()
}

func TestBootstrapAdmin_Live(t *testing.T) {
	ctx := context.Background()
	dsn := emptyDatabase(t)
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	run := func(password string, opts bootstrapAdminOptions) error {
		return runBootstrapAdmin(ctx, dsn, opts, strings.NewReader(password), log)
	}

	if err := run("", bootstrapAdminOptions{IdpRoles: stringList{"dcim-admin"}}); err == nil || !strings.Contains(err.Error(), "-cmd up") {
		t.Fatalf("unmigrated database: err = %v, want a hint to migrate", err)
	}
	migrateUp(t, dsn)

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	q := dbq.New(pool)
	mint := auth.MintConfig{Secret: []byte("test-only"), TTLSecond: 60}
	r := chi.NewRouter()
	(&auth.Handler{Q: q, Mint: mint, Audit: q}).Mount(r,
		auth.Verifying(log, q, auth.VerifierConfig{PrimarySecret: mint.Secret}))
	call := func(method, path, bearer, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.NewDecoder(rec.Body).Decode(&out)
		return rec.Code, out
	}
	capabilities := func(token string) []any {
		t.Helper()
		code, me := call("GET", "/auth/me", token, "")
		if code != http.StatusOK {
			t.Fatalf("/auth/me = %d", code)
		}
		caps, _ := me["capabilities"].([]any)
		return caps
	}
	ssoCaps := func(idpRole string) []any {
		t.Helper()
		sub, email := "sub-"+idpRole, "sso-"+idpRole+"@example.test"
		u, err := q.GetUserBySsoSubject(ctx, sub)
		if err != nil {
			if u, err = q.CreateOidcUser(ctx, dbq.CreateOidcUserParams{Email: email, SsoSubject: &sub}); err != nil {
				t.Fatal(err)
			}
		}
		tok, _, err := auth.Mint(mint, u.ID, []string{idpRole}, false)
		if err != nil {
			t.Fatal(err)
		}
		return capabilities(tok)
	}

	// Migrations alone grant nothing: this is the gap the command fills.
	if caps := ssoCaps("dcim-admin"); len(caps) != 0 {
		t.Fatalf("capabilities before bootstrap = %v, want none", caps)
	}

	const email, password = "admin@example.test", "correct-horse-battery"
	full := bootstrapAdminOptions{IdpRoles: stringList{"dcim-admin", "dcim:admin"}, LocalEmail: email}

	// A rejected password must leave nothing behind, mappings included.
	before := snapshot(t, pool)
	for _, bad := range []string{"", "short", strings.Repeat("x", 73)} {
		if err := run(bad, full); err == nil {
			t.Fatalf("password of %d bytes accepted", len(bad))
		}
	}
	if snapshot(t, pool) != before {
		t.Fatal("a failed run left rows behind")
	}

	if err := run(password+"\n", full); err != nil {
		t.Fatal(err)
	}
	for _, idpRole := range full.IdpRoles {
		if caps := ssoCaps(idpRole); !slices.Contains(caps, any("*")) {
			t.Errorf("SSO role %s: capabilities = %v, want *", idpRole, caps)
		}
	}
	if caps := ssoCaps("dcim-reader"); len(caps) != 0 {
		t.Errorf("unmapped SSO role got %v", caps)
	}
	login := func(pw string) (int, string) {
		body, _ := json.Marshal(map[string]string{"email": email, "password": pw})
		code, out := call("POST", "/auth/login", "", string(body))
		tok, _ := out["access_token"].(string)
		return code, tok
	}
	code, tok := login(password)
	if code != http.StatusOK || !slices.Contains(capabilities(tok), any("*")) {
		t.Errorf("local login = %d, want 200 with *", code)
	}

	var audited int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE actor_label = $1 AND success`, bootstrapActor).Scan(&audited); err != nil {
		t.Fatal(err)
	}
	if audited != 5 { // role, 2 mappings, user, assignment
		t.Errorf("audit rows = %d, want 5", audited)
	}

	// Second run: no change, even when handed a different password.
	before = snapshot(t, pool)
	if err := run("a-different-password", full); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if after := snapshot(t, pool); after != before {
		t.Errorf("second run changed rows:\n%s\nwant:\n%s", after, before)
	}
	if code, _ := login("a-different-password"); code != http.StatusUnauthorized {
		t.Errorf("second run replaced the password (login = %d)", code)
	}

	// Conflicting rows are refused, and nothing changes.
	exec(`INSERT INTO roles (id, name, permission_codes, is_system) VALUES (gen_random_uuid(), 'Other', '[]', false)`)
	exec(`INSERT INTO oidc_role_mappings (id, idp_role, dcim_role_id) SELECT gen_random_uuid(), 'taken', id FROM roles WHERE name = 'Other'`)
	exec(`INSERT INTO oidc_role_mappings (id, idp_role, dcim_role_id, scope_dimension, scope_target)
	      SELECT gen_random_uuid(), 'scoped', id, 'region', 'r1' FROM roles WHERE name = 'EnterpriseAdmin'`)
	exec(`INSERT INTO users (id, email, is_active) VALUES (gen_random_uuid(), 'plain@example.test', true)`)
	refuse := func(name string, opts bootstrapAdminOptions) {
		t.Helper()
		before := snapshot(t, pool)
		if err := run(password, opts); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if snapshot(t, pool) != before {
			t.Errorf("%s: rows changed", name)
		}
	}
	refuse("mapping to another role", bootstrapAdminOptions{IdpRoles: stringList{"new-role", "taken"}})
	refuse("scoped mapping", bootstrapAdminOptions{IdpRoles: stringList{"scoped"}})
	refuse("existing ordinary user", bootstrapAdminOptions{LocalEmail: "plain@example.test"})
	exec(`UPDATE users SET is_active = false WHERE email = $1`, email)
	refuse("disabled administrator", bootstrapAdminOptions{LocalEmail: email})
	exec(`UPDATE roles SET permission_codes = '["inventory:*:read"]' WHERE name = 'EnterpriseAdmin'`)
	refuse("EnterpriseAdmin without *", bootstrapAdminOptions{IdpRoles: stringList{"new-role"}})

	for _, secret := range []string{password, "a-different-password", "$2a$"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("%q leaked to the logs", secret)
		}
	}
	if strings.Contains(snapshot(t, pool), password) {
		t.Error("plaintext password stored in the database")
	}
}
