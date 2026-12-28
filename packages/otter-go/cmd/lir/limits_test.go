package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/usg-dcim/packages/otter-go/internal/lir"
)

// unsized hides the length, so the request is sent chunked.
type unsized struct{ io.Reader }

func TestBodyLimit(t *testing.T) {
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	srv := httptest.NewServer(newRouter(alive, mustAuth(t, &fakeStore{caps: []string{"*"}}), &lir.Handler{Q: emptyLIR{}}))
	defer srv.Close()
	token := bearer(t, uuid.New())

	// Valid JSON of exactly n bytes. The reason is enough for the reject
	// handler, which then finds no such request.
	body := func(n int) string {
		const head, tail = `{"reason":"x","pad":"`, `"}`
		return head + strings.Repeat("a", n-len(head)-len(tail)) + tail
	}
	const tooLarge = `{"detail":"request body is larger than 1 MiB"}`
	for _, tc := range []struct {
		name, authorization string
		body                io.Reader
		code                int
		want                string
	}{
		{"at the limit", token, strings.NewReader(body(1 << 20)), 404, `{"detail":"lir request not found"}`},
		{"one byte over", token, strings.NewReader(body(1<<20 + 1)), 413, tooLarge},
		{"one byte over, chunked", token, unsized{strings.NewReader(body(1<<20 + 1))}, 413, tooLarge},
		{"over, not signed in", "", strings.NewReader(body(1<<20 + 1)), 401, `{"detail":"missing bearer token"}`},
	} {
		req, err := http.NewRequest("POST", srv.URL+"/api/v1/lir/requests/"+uuid.NewString()+"/reject", tc.body)
		if err != nil {
			t.Fatal(err)
		}
		if tc.authorization != "" {
			req.Header.Set("Authorization", tc.authorization)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.code || strings.TrimSpace(string(got)) != tc.want || resp.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s: %d %s, want %d %s", tc.name, resp.StatusCode, got, tc.code, tc.want)
		}
	}
}

func TestServerTimeouts(t *testing.T) {
	srv := newServer(":0", http.NotFoundHandler())
	if srv.ReadHeaderTimeout <= 0 || srv.IdleTimeout <= 0 {
		t.Errorf("header %v, idle %v: both must be set", srv.ReadHeaderTimeout, srv.IdleTimeout)
	}
	if least := srv.ReadHeaderTimeout + requestTimeout; srv.ReadTimeout <= least {
		t.Errorf("ReadTimeout %v: must be set and above %v, or it cancels requests still being handled", srv.ReadTimeout, least)
	}
}

// Calls waiting for the worker's row lock use up the request pool. The
// pod must stay ready, and must still report a database it cannot reach.
func TestReadyz_Live(t *testing.T) {
	db := newLiveDB(t)
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	ctx := context.Background()
	const conns = 5
	h, closeDB, err := newService(ctx, slog.New(slog.DiscardHandler), db.dsn+" role=dcim_lir pool_max_conns=5 pool_min_conns=2")
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	ready := func() int { return send(h, "GET", "/readyz", "", "").Code }
	if got := ready(); got != 200 {
		t.Fatalf("idle: %d", got)
	}

	alloc := db.allocation()
	nic := bearer(t, db.user([]string{"lir:*:*"}, uuid.Nil))
	tx, err := db.owner.Begin(ctx) // stands in for the worker
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM lir_allocations WHERE id = $1 FOR UPDATE`, alloc); err != nil {
		t.Fatal(err)
	}
	codes := make(chan int, conns)
	for range conns {
		go func() {
			codes <- send(h, "POST", "/api/v1/lir/allocations/"+alloc.String()+"/return-request", nic, `{"reason":"x"}`).Code
		}()
	}
	db.eventually("every request connection waits for the lock", func() bool {
		return scan[int](db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) == conns
	})
	if got := ready(); got != 200 {
		t.Errorf("request pool used up, database up: %d, want 200", got)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	won := 0
	for range conns {
		switch code := <-codes; code {
		case 200:
			won++
		case 409:
		default:
			t.Errorf("return-request: %d", code)
		}
	}
	if won != 1 {
		t.Errorf("%d return requests succeeded, want 1", won)
	}

	// Refuse connections to this database and end the open ones.
	name := db.owner.Config().ConnConfig.Database
	server := db.server
	if _, err := server.Exec(ctx, "ALTER DATABASE "+name+" ALLOW_CONNECTIONS false"); err != nil {
		t.Fatal(err)
	}
	if _, err := server.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1`, name); err != nil {
		t.Fatal(err)
	}
	db.eventually("not ready without a database", func() bool { return ready() == 503 })
	if _, err := server.Exec(ctx, "ALTER DATABASE "+name+" ALLOW_CONNECTIONS true"); err != nil {
		t.Fatal(err)
	}
	db.eventually("ready again", func() bool { return ready() == 200 })
}

// Running the script again takes away everything it does not grant, from
// its own two roles only.
func TestRoleScriptRerun_Live(t *testing.T) {
	db := newLiveDB(t)
	rights := `SELECT count(*) FROM (SELECT oid AS rel, relacl AS acl FROM pg_class UNION ALL SELECT attrelid, attacl FROM pg_attribute) a,
		aclexplode(a.acl) g WHERE g.grantee = $1::regrole`
	before := map[string]int{}
	for _, role := range []string{"dcim_lir", "dcim_lir_worker"} {
		before[role] = scan[int](db, rights, role)
	}

	other := "lir_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	db.exec("CREATE ROLE " + other)
	t.Cleanup(func() {
		if _, err := db.server.Exec(context.Background(), "DROP ROLE "+other); err != nil {
			t.Error(err)
		}
	})
	db.exec("CREATE SCHEMA extra")
	db.exec("CREATE TABLE extra.t (id int)")
	db.exec("CREATE SEQUENCE extra.s")
	db.exec("CREATE VIEW extra.v AS SELECT 1 AS x")
	db.exec("GRANT SELECT ON collectors TO dcim_lir, dcim_lir_worker, " + other)
	db.exec("GRANT UPDATE (name) ON sites TO dcim_lir, " + other)
	db.exec("GRANT ALL ON extra.t, extra.v TO dcim_lir_worker")
	db.exec("GRANT ALL ON SEQUENCE extra.s TO dcim_lir")
	db.exec("GRANT UPDATE ON lir_allocations TO dcim_lir")
	db.exec("GRANT CREATE ON SCHEMA public TO dcim_lir, " + other)
	database := scan[string](db, "SELECT current_database()")
	db.exec("GRANT CREATE ON DATABASE " + database + " TO dcim_lir_worker, " + other)
	db.exec("ALTER ROLE dcim_lir CREATEDB BYPASSRLS")
	others := scan[int](db, rights, other)

	db.exec(db.roleScript())
	for role, want := range before {
		if got := scan[int](db, rights, role); got != want {
			t.Errorf("%s holds %d rights after the rerun, want %d", role, got, want)
		}
	}
	if got := scan[int](db, rights, other); got != others || got == 0 {
		t.Errorf("another role's rights changed: %d, had %d", got, others)
	}
	if scan[bool](db, `SELECT rolcreatedb OR rolbypassrls FROM pg_roles WHERE rolname = 'dcim_lir'`) {
		t.Error("role attributes were not reset")
	}
	creates := `SELECT has_schema_privilege($1, 'public', 'CREATE')::int + has_database_privilege($1, current_database(), 'CREATE')::int`
	for role, want := range map[string]int{"dcim_lir": 0, "dcim_lir_worker": 0, other: 2} {
		if got := scan[int](db, creates, role); got != want {
			t.Errorf("%s may create in %d of schema and database, want %d", role, got, want)
		}
	}

	// A right someone other than the owner granted cannot be taken back,
	// so the script must fail instead of leaving it there unnoticed.
	db.exec("GRANT SELECT ON collectors TO " + other + " WITH GRANT OPTION")
	db.exec("SET ROLE " + other + "; GRANT SELECT ON collectors TO dcim_lir; RESET ROLE")
	_, err := db.owner.Exec(context.Background(), db.roleScript(), pgx.QueryExecModeSimpleProtocol)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || !strings.Contains(pgErr.Message, "dcim_lir still has rights (ALL) on TABLE collectors") {
		t.Errorf("err = %v, want the leftover right named", err)
	}
	db.exec("DROP OWNED BY " + other + " CASCADE")
}

// What the script does not take back, it must report, and it must not
// delete anything a role owns.
func TestRoleScriptWarnings_Live(t *testing.T) {
	db := newLiveDB(t)
	cfg, err := pgx.ParseConfig(db.dsn)
	if err != nil {
		t.Fatal(err)
	}
	var warnings []string
	cfg.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
		if n.Severity == "WARNING" {
			warnings = append(warnings, strings.TrimSuffix(n.Message, "; this script does not change that"))
		}
	}
	conn, err := pgx.ConnectConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	run := func() []string {
		t.Helper()
		warnings = nil
		if _, err := conn.Exec(context.Background(), db.roleScript(), pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		slices.Sort(warnings)
		return warnings
	}

	// CONNECT is something an operator may have to grant.
	db.exec("GRANT CONNECT ON DATABASE " + scan[string](db, "SELECT current_database()") + " TO dcim_lir")
	if got := run(); len(got) != 0 {
		t.Errorf("warnings without extra rights: %q", got)
	}

	db.exec("CREATE SCHEMA extra")
	db.exec("CREATE FUNCTION extra.f() RETURNS int LANGUAGE sql AS 'SELECT 1'")
	db.exec("CREATE TABLE extra.owned (id int)")
	db.exec("GRANT USAGE ON SCHEMA extra TO dcim_lir")
	db.exec("GRANT EXECUTE ON FUNCTION extra.f() TO dcim_lir_worker")
	db.exec("ALTER DEFAULT PRIVILEGES IN SCHEMA extra GRANT SELECT ON TABLES TO dcim_lir")
	db.exec("ALTER TABLE extra.owned OWNER TO dcim_lir_worker")
	owner := scan[string](db, "SELECT current_user::text")
	want := []string{
		"dcim_lir has rights in default privileges on new relations belonging to role " + owner + " in schema extra",
		"dcim_lir has rights in schema extra",
		"dcim_lir_worker has rights in function extra.f()",
		"dcim_lir_worker owns table extra.owned",
	}
	if got := run(); !slices.Equal(got, want) {
		t.Errorf("warnings = %q, want %q", got, want)
	}
	if !scan[bool](db, "SELECT to_regclass('extra.owned') IS NOT NULL") {
		t.Error("the script deleted a table the role owns")
	}
}
