package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
	"github.com/usg-dcim/packages/otter-go/internal/lir"
	"github.com/usg-dcim/packages/otter-go/internal/lir/arin"
)

// liveDB is a migrated throwaway database with db/roles/lir-role.sql
// applied. api and worker act as the restricted roles, owner as the
// superuser.
type liveDB struct {
	t                  *testing.T
	owner, api, worker *pgxpool.Pool
	server             *pgxpool.Pool // on the database DCIM_PG_TEST_DSN names
	dsn                string
}

// newLiveDB creates the database on the server named by
// DCIM_PG_TEST_DSN (TimescaleDB, superuser) and drops it afterwards.
// The roles are dropped too, unless the server already had them.
func newLiveDB(t *testing.T) *liveDB {
	t.Helper()
	base := os.Getenv("DCIM_PG_TEST_DSN")
	if base == "" {
		t.Skip("DCIM_PG_TEST_DSN not set")
	}
	ctx := context.Background()
	open := func(cfg *pgxpool.Config) *pgxpool.Pool {
		p, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	cfg, err := pgxpool.ParseConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	server := open(cfg)
	t.Cleanup(server.Close)
	exec := func(p *pgxpool.Pool, q string) {
		t.Helper()
		if _, err := p.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, role := range []string{"dcim_lir", "dcim_lir_worker"} {
		var exists bool
		if err := server.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", role).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			t.Cleanup(func() {
				if _, err := server.Exec(ctx, "DROP ROLE IF EXISTS "+role); err != nil {
					t.Errorf("drop role %s: %v", role, err)
				}
			})
		}
	}
	name := "lir_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	exec(server, "CREATE DATABASE "+name)
	t.Cleanup(func() {
		if _, err := server.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})

	c := cfg.ConnConfig
	dsn := fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s", c.Host, c.Port, c.User, c.Password, name)
	sqlDB, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	goose.SetBaseFS(os.DirFS("../otter-go-migrate"))
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatal(err)
	}
	if err := goose.UpContext(ctx, sqlDB, "migrations"); err != nil {
		t.Fatal(err)
	}

	// role "" keeps the superuser. SET ROLE applies the same privilege
	// checks as signing in as the role, without giving it a password.
	pool := func(role string) *pgxpool.Pool {
		cfg, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		if role != "" {
			cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
				_, err := conn.Exec(ctx, "SET ROLE "+role)
				return err
			}
		}
		p := open(cfg)
		t.Cleanup(p.Close)
		return p
	}
	db := &liveDB{t: t, owner: pool(""), server: server, dsn: dsn}
	exec(db.owner, db.roleScript())
	exec(db.owner, db.roleScript()) // must be repeatable
	db.api, db.worker = pool("dcim_lir"), pool("dcim_lir_worker")
	return db
}

func (db *liveDB) roleScript() string {
	db.t.Helper()
	script, err := os.ReadFile("../../db/roles/lir-role.sql")
	if err != nil {
		db.t.Fatal(err)
	}
	return string(script)
}

func (db *liveDB) eventually(what string, ok func() bool) {
	db.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			db.t.Fatalf("timed out: %s", what)
		}
	}
}

// allocation creates an active allocation and all it refers to.
func (db *liveDB) allocation() uuid.UUID {
	org, user := db.organization("Org"), db.user(nil, uuid.Nil)
	fabric, vrf, source, tenant, pool, request, id := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	db.exec(`INSERT INTO fabrics (id, name, slug, recursive_engine) VALUES ($1, 'Test', 'test', 'coredns')`, fabric)
	db.exec(`INSERT INTO vrfs (id, fabric_id, name, is_default) VALUES ($1, $2, 'default', TRUE)`, vrf, fabric)
	db.exec(`INSERT INTO supernets (id, fabric_id, vrf_id, prefix) VALUES ($1, $3, $4, '10.20.0.0/24'), ($2, $3, $4, '10.20.0.0/28')`, source, tenant, fabric, vrf)
	db.exec(`INSERT INTO lir_pools (id, name, slug, ip_family, min_prefix_length, max_prefix_length) VALUES ($1, 'P', 'p', 4, 25, 30)`, pool)
	db.exec(`INSERT INTO lir_requests (id, organization_id, requester_user_id, ip_family, prefix_length, justification) VALUES ($1, $2, $3, 4, 28, 'x')`, request, org, user)
	db.exec(`INSERT INTO lir_allocations (id, request_id, organization_id, pool_id, pool_supernet_id, tenant_supernet_id, prefix, allocated_by_user_id)
		VALUES ($1, $2, $3, $4, $5, $6, '10.20.0.0/28', $7)`, id, request, org, pool, source, tenant, user)
	return id
}

func (db *liveDB) exec(q string, args ...any) {
	db.t.Helper()
	if _, err := db.owner.Exec(context.Background(), q, args...); err != nil {
		db.t.Fatalf("%s: %v", q, err)
	}
}

func scan[T any](db *liveDB, q string, args ...any) T {
	db.t.Helper()
	var v T
	if err := db.owner.QueryRow(context.Background(), q, args...).Scan(&v); err != nil {
		db.t.Fatalf("%s: %v", q, err)
	}
	return v
}

// user creates an account holding caps, limited to org when it is set.
func (db *liveDB) user(caps []string, org uuid.UUID) uuid.UUID {
	db.t.Helper()
	id, role, assignment := uuid.New(), uuid.New(), uuid.New()
	codes, _ := json.Marshal(caps)
	db.exec(`INSERT INTO users (id, email, is_active) VALUES ($1, $2, TRUE)`, id, id.String()+"@example.test")
	db.exec(`INSERT INTO roles (id, name, permission_codes, is_system) VALUES ($1, $2, $3::json, FALSE)`, role, role.String(), string(codes))
	db.exec(`INSERT INTO user_roles (id, user_id, role_id) VALUES ($1, $2, $3)`, assignment, id, role)
	if org != uuid.Nil {
		db.exec(`INSERT INTO role_scopes (id, assignment_id, scope_type, target_id) VALUES ($1, $2, 'organization', $3)`,
			uuid.New(), assignment, org.String())
	}
	return id
}

func (db *liveDB) organization(name string) uuid.UUID {
	id := uuid.New()
	db.exec(`INSERT INTO organizations (id, name, address_line1, city, country, admin_poc_name, admin_poc_email,
		tech_poc_name, tech_poc_email, abuse_poc_name, abuse_poc_email)
		VALUES ($1, $2, '1 Test St', 'Testville', 'US', 'A', 'a@example.test', 'T', 't@example.test', 'B', 'b@example.test')`, id, name)
	return id
}

func (db *liveDB) router() http.Handler {
	pool := httpx.NameRequests(db.api)
	q := dbq.New(pool)
	return newRouter(db.api.Ping, defaultClientIP, mustAuth(db.t, q), lir.NewHandler(pool))
}

// call sends a request to /api/v1/lir, checks the status and decodes the
// response into a map.
func call(t *testing.T, h http.Handler, method, path, authorization, body string, want int) map[string]any {
	t.Helper()
	rec := send(h, method, "/api/v1/lir"+path, authorization, body)
	if rec.Code != want {
		t.Fatalf("%s %s: %d %s, want %d", method, path, rec.Code, rec.Body, want)
	}
	out := map[string]any{}
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestRestrictedRole_Live(t *testing.T) {
	db := newLiveDB(t)
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	h := db.router()

	orgA, orgB := db.organization("Org A"), db.organization("Org B")
	nic := bearer(t, db.user([]string{"lir:*:*"}, uuid.Nil))
	tenant := bearer(t, db.user([]string{"lir:requests:*", "lir:allocations:*"}, orgA))
	fabric, vrf, source, spare := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	db.exec(`INSERT INTO fabrics (id, name, slug, recursive_engine) VALUES ($1, 'Test', 'test', 'coredns')`, fabric)
	db.exec(`INSERT INTO vrfs (id, fabric_id, name, is_default) VALUES ($1, $2, 'default', TRUE)`, vrf, fabric)
	db.exec(`INSERT INTO supernets (id, fabric_id, vrf_id, prefix) VALUES ($1, $3, $4, '10.20.0.0/24'), ($2, $3, $4, '10.30.0.0/24')`,
		source, spare, fabric, vrf)

	if rec := send(h, "GET", "/readyz", "", ""); rec.Code != 200 {
		t.Fatalf("/readyz: %d %s", rec.Code, rec.Body)
	}

	// Pools.
	poolBody := `{"name":"P1","slug":"p1","ip_family":4,"min_prefix_length":25,"max_prefix_length":30,"arin_parent_net_handle":"NET-1"}`
	call(t, h, "POST", "/pools", tenant, poolBody, 403)
	pool := call(t, h, "POST", "/pools", nic, poolBody, 201)["id"].(string)
	call(t, h, "PATCH", "/pools/"+pool, nic, `{"name":"P2","slug":"p2","description":"d","fabric_id":"`+fabric.String()+`",
		"classification":"c","min_prefix_length":26,"max_prefix_length":29,"default_supernet_purpose":"data",
		"arin_parent_net_handle":"NET-2","enabled":true}`, 200)
	call(t, h, "POST", "/pools/"+pool+"/supernets", nic, `{"supernet_id":"`+source.String()+`"}`, 204)
	call(t, h, "POST", "/pools/"+pool+"/supernets", nic, `{"supernet_id":"`+spare.String()+`"}`, 204)
	call(t, h, "DELETE", "/pools/"+pool+"/supernets/"+spare.String(), nic, "", 204)
	if n := call(t, h, "GET", "/pools/"+pool+"/supernets", nic, "", 200)["total"]; n != 1.0 {
		t.Errorf("source supernets: %v, want 1", n)
	}
	call(t, h, "GET", "/pools", nic, "", 200)
	call(t, h, "GET", "/pools/"+pool, nic, "", 200)
	// An administrator limited to one organization reads pools, no more.
	limited := bearer(t, db.user([]string{"lir:*:*"}, orgA))
	call(t, h, "POST", "/pools", limited, poolBody, 403)
	call(t, h, "PATCH", "/pools/"+pool, limited, `{"enabled":false}`, 403)
	call(t, h, "DELETE", "/pools/"+pool, limited, "", 403)
	call(t, h, "POST", "/pools/"+pool+"/supernets", limited, `{"supernet_id":"`+spare.String()+`"}`, 403)
	call(t, h, "DELETE", "/pools/"+pool+"/supernets/"+source.String(), limited, "", 403)
	call(t, h, "GET", "/pools", limited, "", 200)
	if got := call(t, h, "GET", "/pools/"+pool, limited, "", 200); got["enabled"] != true {
		t.Errorf("pool after refused changes: %v", got)
	}
	if n := call(t, h, "GET", "/pools/"+pool+"/supernets", limited, "", 200)["total"]; n != 1.0 {
		t.Errorf("source supernets after refused changes: %v, want 1", n)
	}
	other := call(t, h, "POST", "/pools", nic, `{"name":"P3","slug":"p3","ip_family":6,"min_prefix_length":48,"max_prefix_length":64}`, 201)["id"].(string)
	call(t, h, "DELETE", "/pools/"+other, nic, "", 204)

	// Requests. Foreign keys are checked without rights on organizations
	// and sites: an unknown site is a 409, not a 500.
	request := func(org uuid.UUID, extra string) string {
		return `{"organization_id":"` + org.String() + `","pool_id":"` + pool + `","ip_family":4,"prefix_length":28,"justification":"test"` + extra + `}`
	}
	call(t, h, "POST", "/requests", tenant, request(orgB, ""), 403)
	call(t, h, "POST", "/requests", nic, request(orgA, `,"site_id":"`+uuid.NewString()+`"`), 409)
	// A tenant can name its own site. Others, and ones that don't exist, get
	// one answer, whichever way the scope reaches sites.
	region, ownSite, otherSite, group := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	db.exec(`INSERT INTO regions (id, name, code) VALUES ($1, 'R1', 'R1')`, region)
	db.exec(`INSERT INTO sites (id, region_id, name, code, organization_id, lifecycle_state, metadata_json)
		VALUES ($1, $3, 'A', 'A', $4, 'active', '{}'), ($2, $3, 'B', 'B', $5, 'active', '{}')`, ownSite, otherSite, region, orgA, orgB)
	db.exec(`INSERT INTO site_groups (id, name, kind) VALUES ($1, 'G1', 'other')`, group)
	db.exec(`INSERT INTO site_group_memberships (id, site_id, group_id) VALUES (gen_random_uuid(), $1, $2)`, otherSite, group)
	atSite := func(site uuid.UUID) string { return request(orgA, `,"site_id":"`+site.String()+`"`) }
	call(t, h, "POST", "/requests", tenant, atSite(ownSite), 201)
	foreign, missing := call(t, h, "POST", "/requests", tenant, atSite(otherSite), 403), call(t, h, "POST", "/requests", tenant, atSite(uuid.New()), 403)
	if foreign["detail"] != missing["detail"] {
		t.Errorf("foreign site: %v, missing site: %v; want the same", foreign, missing)
	}
	grouped := db.user([]string{"lir:requests:create"}, orgA)
	db.exec(`INSERT INTO role_scopes (id, assignment_id, scope_type, target_id)
		SELECT gen_random_uuid(), id, 'site_group', $2 FROM user_roles WHERE user_id = $1`, grouped, group.String())
	call(t, h, "POST", "/requests", bearer(t, grouped), atSite(otherSite), 201)
	db.exec(`DELETE FROM lir_requests`)

	// Someone limited to an organization decides nothing, not even there.
	reqA := call(t, h, "POST", "/requests", tenant, request(orgA, ""), 201)["id"].(string)
	call(t, h, "POST", "/requests/"+reqA+"/approve", limited, "", 403)
	call(t, h, "POST", "/requests/"+reqA+"/reject", limited, `{"reason":"x"}`, 403)
	reqB := call(t, h, "POST", "/requests", nic, request(orgB, ""), 201)["id"].(string)
	cancelled := call(t, h, "POST", "/requests", tenant, request(orgA, ""), 201)["id"].(string)
	call(t, h, "POST", "/requests/"+cancelled+"/cancel", tenant, `{"notes":"n"}`, 200)
	call(t, h, "GET", "/requests/"+reqA, tenant, "", 200)
	call(t, h, "GET", "/requests/"+reqB, tenant, "", 404)
	if n := call(t, h, "GET", "/requests", tenant, "", 200)["total"]; n != 2.0 {
		t.Errorf("tenant sees %v requests, want 2", n)
	}

	// Approve carves the lowest free block and gives it to the tenant.
	allocation := call(t, h, "POST", "/requests/"+reqA+"/approve", nic, `{"notes":"ok"}`, 200)["allocation"].(map[string]any)
	if allocation["prefix"] != "10.20.0.0/28" || allocation["arin_status"] != "pending" {
		t.Errorf("allocation %v", allocation)
	}
	allocA := allocation["id"].(string)
	if got := scan[string](db, `SELECT s.prefix::text || ' ' || f.slug || ' ' || s.owner_organization_id || ' ' || s.purpose
		FROM supernets s JOIN fabrics f ON f.id = s.fabric_id WHERE s.id = $1`, allocation["tenant_supernet_id"]); got != "10.20.0.0/28 lir-unassigned "+orgA.String()+" data" {
		t.Errorf("tenant supernet: %s", got)
	}
	call(t, h, "POST", "/requests/"+reqB+"/reject", nic, `{"reason":"no"}`, 200)
	asks := bearer(t, db.user([]string{"lir:requests:create"}, uuid.Nil))
	reqB2 := call(t, h, "POST", "/requests", asks, request(orgB, ""), 201)["id"].(string)
	allocB := call(t, h, "POST", "/requests/"+reqB2+"/approve", nic, "", 200)["allocation"].(map[string]any)
	if allocB["prefix"] != "10.20.0.16/28" {
		t.Errorf("second allocation: %v", allocB["prefix"])
	}
	call(t, h, "DELETE", "/pools/"+pool, nic, "", 409)

	// Allocations: scope, retry and return.
	call(t, h, "GET", "/allocations/"+allocA, tenant, "", 200)
	call(t, h, "GET", "/allocations/"+allocB["id"].(string), tenant, "", 404)
	if n := call(t, h, "GET", "/allocations", tenant, "", 200)["total"]; n != 1.0 {
		t.Errorf("tenant sees %v allocations, want 1", n)
	}
	db.exec(`UPDATE lir_allocations SET arin_status = 'failed' WHERE id = $1`, allocA)
	if rec := send(h, "POST", "/api/v1/lir/allocations/"+allocA+"/arin/retry", nic, ""); rec.Code >= 300 {
		t.Fatalf("retry: %d %s", rec.Code, rec.Body)
	}
	db.exec(`UPDATE lir_allocations SET arin_status = 'registered', arin_net_handle = 'NET-X' WHERE id = $1`, allocA)
	call(t, h, "POST", "/allocations/"+allocA+"/return-request", tenant, `{"reason":"done"}`, 200)
	if got := call(t, h, "POST", "/allocations/"+allocA+"/return-confirm", nic, "", 200); got["status"] != "returned" || got["arin_status"] != "removing" {
		t.Errorf("after return: %v %v", got["status"], got["arin_status"])
	}

	// API token, with its last-used time.
	token := "dcim_" + uuid.NewString()
	owner := db.user([]string{"lir:pools:read"}, uuid.Nil)
	db.exec(`INSERT INTO api_tokens (id, name, owner_user_id, token_hash, permission_codes, scope_json, revoked)
		VALUES ($1, 't', $2, $3, '["lir:pools:read"]', '{}', FALSE)`, uuid.New(), owner, sha(token))
	call(t, h, "GET", "/pools", "Bearer "+token, "", 200)
	if !scan[bool](db, `SELECT last_used_at IS NOT NULL FROM api_tokens WHERE owner_user_id = $1`, owner) {
		t.Error("API token last_used_at not updated")
	}

	// Credentials that must be refused.
	disabled := db.user([]string{"*"}, uuid.Nil)
	db.exec(`UPDATE users SET is_active = FALSE WHERE id = $1`, disabled)
	call(t, h, "GET", "/pools", bearer(t, disabled), "", 401)
	revoked := bearer(t, db.user([]string{"*"}, uuid.Nil))
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(strings.TrimPrefix(revoked, "Bearer "), claims); err != nil {
		t.Fatal(err)
	}
	call(t, h, "GET", "/pools", revoked, "", 200)
	db.exec(`INSERT INTO revoked_jtis (jti, expires_at) VALUES ($1, NOW() + INTERVAL '1 hour')`, claims["jti"])
	call(t, h, "GET", "/pools", revoked, "", 401)

	// An unused collector token is refused and stays unused. otter-go
	// answers 403; this role cannot read collectors, so it is 401.
	enroll := "enroll_" + uuid.NewString()
	db.collector(enroll)
	call(t, h, "GET", "/pools", "Bearer "+enroll, "", 401)
	if scan[int](db, `SELECT count(*) FROM collectors WHERE enrollment_activated_at IS NOT NULL`) != 0 {
		t.Error("the refused enroll_ token was activated")
	}

	// audit.Record only logs a failed write, so check the rows.
	want := []string{
		"lir.allocation.arin.retry", "lir.allocation.return-confirm", "lir.allocation.return-request",
		"lir.pool.attach_supernet", "lir.pool.create", "lir.pool.delete", "lir.pool.detach_supernet", "lir.pool.update",
		"lir.request.approve", "lir.request.cancel", "lir.request.reject", "lir.request.submit",
	}
	got := scan[[]string](db, `SELECT array_agg(DISTINCT action::text) FROM audit_log WHERE action LIKE 'lir.%' AND actor_user_id IS NOT NULL AND success`)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("audited actions:\n%v\nwant:\n%v", got, want)
	}
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (db *liveDB) collector(token string) {
	region, site := uuid.New(), uuid.New()
	db.exec(`INSERT INTO regions (id, name, code) VALUES ($1, 'R', 'R')`, region)
	db.exec(`INSERT INTO sites (id, region_id, name, code, lifecycle_state, metadata_json) VALUES ($1, $2, 'S', 'S', 'active', '{}')`, site, region)
	db.exec(`INSERT INTO collectors (id, site_id, name, enrollment_token_hash, status, enabled, capabilities, buffered_samples) VALUES ($1, $2, 'C', $3, 'pending', TRUE, '[]', 0)`,
		uuid.New(), site, sha(token))
}

func TestRestrictedRole_RefusesTheRest_Live(t *testing.T) {
	db := newLiveDB(t)
	refused := func(name string, pool *pgxpool.Pool, statements ...string) {
		for _, q := range statements {
			_, err := pool.Exec(context.Background(), q)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != pgInsufficientPrivilege {
				t.Errorf("%s: %s: %v, want permission denied", name, q, err)
			}
		}
	}
	// What sign-in reads to resolve the scope on a role mapping.
	for _, q := range []string{
		`SELECT id, code FROM regions`,
		`SELECT id, code, region_id, organization_id FROM sites`,
		`SELECT site_id, group_id FROM site_group_memberships`,
		`SELECT id, name FROM site_groups`,
		`SELECT id, name FROM organizations`,
		`SELECT id, slug FROM fabrics`,
	} {
		if _, err := db.api.Exec(context.Background(), q); err != nil {
			t.Errorf("api: %s: %v", q, err)
		}
	}
	refused("api", db.api,
		`SELECT value FROM system_settings`,
		`UPDATE system_settings SET value = '1'`,
		`SELECT id FROM collectors`,
		`SELECT admin_poc_email FROM organizations`,
		`SELECT name FROM regions`,
		`SELECT name FROM sites`,
		`SELECT description FROM site_groups`,
		`UPDATE sites SET code = 'x'`,
		`SELECT id FROM audit_log`,
		`DELETE FROM audit_log`,
		`UPDATE audit_log SET action = 'x'`,
		`UPDATE users SET password_hash = 'x'`,
		`UPDATE users SET is_active = TRUE`,
		`INSERT INTO users (id, email, is_active, password_hash) VALUES (gen_random_uuid(), 'x', TRUE, 'x')`,
		`INSERT INTO user_roles (id, user_id, role_id) SELECT gen_random_uuid(), id, id FROM users`,
		`UPDATE roles SET permission_codes = '["*"]'`,
		`UPDATE api_tokens SET permission_codes = '["*"]'`,
		`DELETE FROM revoked_jtis`,
		`DELETE FROM supernets`,
		`UPDATE supernets SET owner_organization_id = NULL`,
		`UPDATE lir_requests SET organization_id = gen_random_uuid()`,
		`DELETE FROM lir_requests`,
		`UPDATE lir_allocations SET arin_net_handle = 'x'`,
		`DELETE FROM lir_allocations`,
		`SELECT description FROM fabrics`,
		`SELECT description FROM vrfs`,
		`CREATE TABLE x (id int)`,
		`TRUNCATE lir_pools`,
	)
	refused("worker", db.worker,
		`SELECT id FROM users`,
		`SELECT id FROM api_tokens`,
		`SELECT id FROM lir_requests`,
		`SELECT id FROM supernets`,
		`INSERT INTO audit_log (id, occurred_at, action, success) VALUES (gen_random_uuid(), NOW(), 'x', TRUE)`,
		`UPDATE system_settings SET value = '1'`,
		`UPDATE lir_pools SET enabled = FALSE`,
		`UPDATE lir_allocations SET status = 'returned'`,
		`UPDATE lir_allocations SET prefix = '10.0.0.0/8'`,
		`INSERT INTO lir_allocations (id) VALUES (gen_random_uuid())`,
		`DELETE FROM lir_allocations`,
	)
}

const pgInsufficientPrivilege = "42501"

// First console sign-in of one user through two instances at once, as
// the restricted role.
func TestConsoleSignIn_Live(t *testing.T) {
	db := newLiveDB(t)
	cleanEnv(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := key.PublicKey.Bytes() // 04||x||y
	if err != nil {
		t.Fatal(err)
	}
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "EC", "crv": "P-256", "kid": "k1", "use": "sig", "alg": "ES256",
			"x": base64.RawURLEncoding.EncodeToString(pub[1:33]), "y": base64.RawURLEncoding.EncodeToString(pub[33:65]),
		}}})
	}))
	defer jwks.Close()
	t.Setenv("OTTER_AUTH_MODE", "console")
	t.Setenv("OTTER_CONSOLE_ISSUER", "https://console.test")
	t.Setenv("OTTER_CONSOLE_JWKS_URL", jwks.URL)
	t.Setenv("OTTER_CONSOLE_REQUIRED_ACR", "urn:test:cac")
	role := uuid.New()
	db.exec(`INSERT INTO roles (id, name, permission_codes, is_system) VALUES ($1, 'lir', '["lir:*:*"]', FALSE)`, role)
	db.exec(`INSERT INTO oidc_role_mappings (id, idp_role, dcim_role_id, claim_source) VALUES ($1, 'dcim:lir-test', $2, 'keycloak')`, uuid.New(), role)

	request := func(h http.Handler, aud, sub, idpRole, method, body string) int {
		now := time.Now()
		tok := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
			"iss": "https://console.test", "aud": aud, "sub": sub, "acr": "urn:test:cac", "sid": "s", "jti": uuid.NewString(),
			"roles": []string{idpRole}, "iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(time.Minute).Unix(),
		})
		tok.Header["typ"], tok.Header["kid"] = "console-assertion+jwt", "k1"
		s, err := tok.SignedString(key)
		if err != nil {
			t.Error(err)
		}
		req := httptest.NewRequest(method, "/api/v1/lir/pools", strings.NewReader(body))
		req.Header.Set(auth.ConsoleAssertionHeader, s)
		req.Header.Set(auth.CSRFHeader, "1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	get := func(h http.Handler, aud string) int { return request(h, aud, "kc-1", "dcim:lir-test", "GET", "") }
	instances := []http.Handler{db.router(), db.router()}
	if code := get(instances[0], "dcim"); code != 401 {
		t.Errorf("aud=dcim: %d, want 401", code)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if code := get(instances[i%2], "lir"); code != 200 {
				t.Errorf("aud=lir: %d, want 200", code)
			}
		})
	}
	wg.Wait()
	if n := scan[int](db, `SELECT count(*) FROM users WHERE sso_subject = 'kc-1'`); n != 1 {
		t.Errorf("%d accounts, want 1", n)
	}
	if n := scan[int](db, `SELECT count(*) FROM audit_log WHERE action = 'auth.console_jit_create'`); n != 1 {
		t.Errorf("%d account creation audit rows, want 1", n)
	}

	// A later sign-in, from a process that has not cached the account.
	db.exec(`UPDATE users SET last_login_at = NULL WHERE sso_subject = 'kc-1'`)
	if code := get(db.router(), "lir"); code != 200 {
		t.Errorf("second sign-in: %d", code)
	}
	if !scan[bool](db, `SELECT last_login_at IS NOT NULL FROM users WHERE sso_subject = 'kc-1'`) {
		t.Error("last_login_at not updated")
	}

	// The scope on a mapping limits pool changes, not reads.
	db.organization("Org A")
	db.exec(`INSERT INTO oidc_role_mappings (id, idp_role, dcim_role_id, claim_source, scope_dimension, scope_target)
		VALUES ($1, 'dcim:lir-org-a', $2, 'keycloak', 'organization', 'Org A')`, uuid.New(), role)
	const poolBody = `{"name":"P","slug":"p","ip_family":4,"min_prefix_length":25,"max_prefix_length":30}`
	for _, tc := range []struct {
		idpRole, method, body string
		want                  int
	}{
		{"dcim:lir-org-a", "GET", "", 200},
		{"dcim:lir-org-a", "POST", poolBody, 403},
		{"dcim:lir-test", "POST", poolBody, 201},
	} {
		if code := request(instances[0], "lir", "sub-"+tc.idpRole, tc.idpRole, tc.method, tc.body); code != tc.want {
			t.Errorf("%s /pools as %s: %d, want %d", tc.method, tc.idpRole, code, tc.want)
		}
	}
}

// The worker as its restricted role, against a fake ARIN.
func TestWorker_Live(t *testing.T) {
	db := newLiveDB(t)
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	var calls atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method == http.MethodPost {
			_, _ = io.WriteString(w, `<net xmlns="http://www.arin.net/regrws/core/v1"><handle>NET-NEW</handle><netHandle>NET-NEW</netHandle></net>`)
		}
	}))
	defer fake.Close()

	h, org := db.router(), db.organization("Org")
	nic := bearer(t, db.user([]string{"lir:*:*"}, uuid.Nil))
	fabric, vrf, source := uuid.New(), uuid.New(), uuid.New()
	db.exec(`INSERT INTO fabrics (id, name, slug, recursive_engine) VALUES ($1, 'Test', 'test', 'coredns')`, fabric)
	db.exec(`INSERT INTO vrfs (id, fabric_id, name, is_default) VALUES ($1, $2, 'default', TRUE)`, vrf, fabric)
	db.exec(`INSERT INTO supernets (id, fabric_id, vrf_id, prefix) VALUES ($1, $2, $3, '10.20.0.0/24')`, source, fabric, vrf)
	pool := call(t, h, "POST", "/pools", nic, `{"name":"P","slug":"p","ip_family":4,"min_prefix_length":25,"max_prefix_length":30,"arin_parent_net_handle":"NET-1"}`, 201)["id"].(string)
	call(t, h, "POST", "/pools/"+pool+"/supernets", nic, `{"supernet_id":"`+source.String()+`"}`, 204)
	asks := bearer(t, db.user([]string{"lir:requests:create"}, uuid.Nil))
	req := call(t, h, "POST", "/requests", asks, `{"organization_id":"`+org.String()+`","pool_id":"`+pool+`","ip_family":4,"prefix_length":28,"justification":"x"}`, 201)["id"].(string)
	alloc := call(t, h, "POST", "/requests/"+req+"/approve", nic, "", 200)["allocation"].(map[string]any)["id"].(string)

	// run drives two workers until the row reaches status, or for a
	// moment when status is "".
	run := func(status string) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				w := arin.NewWorker(db.worker, dbq.New(db.worker), slog.New(slog.DiscardHandler))
				w.Tick = 20 * time.Millisecond
				w.Run(ctx)
			})
		}
		deadline := time.Now().Add(10 * time.Second)
		if status == "" {
			deadline = time.Now().Add(300 * time.Millisecond)
		}
		for time.Now().Before(deadline) && scan[string](db, `SELECT arin_status FROM lir_allocations WHERE id = $1`, alloc) != status {
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
		wg.Wait()
	}
	row := func() string {
		return scan[string](db, `SELECT concat_ws(' ', arin_status, arin_net_handle, arin_attempts, arin_last_error) FROM lir_allocations WHERE id = $1`, alloc)
	}

	db.exec(`INSERT INTO system_settings (key, value) VALUES ('arin.regrws.endpoint', to_json($1::text)), ('arin.regrws.api_key', '"test-key"')`, fake.URL)
	run("")
	if calls.Load() != 0 || row() != "pending 0" {
		t.Fatalf("not enabled: %d calls, row %q", calls.Load(), row())
	}
	db.exec(`INSERT INTO system_settings (key, value) VALUES ('arin.regrws.enabled', 'true')`)
	run("registered")
	if calls.Load() != 1 || row() != "registered NET-NEW 1" {
		t.Fatalf("after submit: %d calls, row %q", calls.Load(), row())
	}
	call(t, h, "POST", "/allocations/"+alloc+"/return-request", nic, `{"reason":"done"}`, 200)
	call(t, h, "POST", "/allocations/"+alloc+"/return-confirm", nic, "", 200)
	run("removed")
	if calls.Load() != 2 || row() != "removed NET-NEW 1" {
		t.Fatalf("after return: %d calls, row %q", calls.Load(), row())
	}
}
