package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pressly/goose/v3"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
	"github.com/usg-dcim/packages/otter-go/internal/ipam"
	"github.com/usg-dcim/packages/otter-go/internal/lir"
)

// A confirmed return takes the block from the tenant. The LIR API runs as
// the restricted role dcim_lir, the IPAM API as otter-go does.

const (
	msgBlockInUse = "the block is still in use; delete its subnets and child supernets, then confirm the return again"

	// For the upgrade notes: blocks returned before migration 00072, and
	// ranges that two allocations hold.
	returnedBlocksQuery  = "testdata/returned-blocks-query.sql"
	rangesHeldTwiceQuery = "testdata/ranges-held-twice-query.sql"

	reportTimeout = 20 * time.Second
)

// returnEnv is a network with sources, and people to ask and decide.
type returnEnv struct {
	*liveDB
	lir, ipam http.Handler
	nic, asks string // authorization headers
	sources   []uuid.UUID
}

func newReturnEnv(t *testing.T, prefixes ...string) *returnEnv {
	t.Helper()
	db := newLiveDB(t)
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	q := dbq.New(httpx.NameRequests(db.owner))
	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		r.Use(mustAuth(t, q))
		(&ipam.Handler{Q: q, Audit: q}).Mount(r)
	})
	return &returnEnv{liveDB: db, lir: db.router(), ipam: r,
		nic:     bearer(t, db.user([]string{"lir:*:*", "ipam:*:*"}, uuid.Nil)),
		asks:    bearer(t, db.user([]string{"lir:requests:create"}, uuid.Nil)), // not the one who approves
		sources: db.network(prefixes...)}
}

// in is e for a subtest, so that a failure ends that one.
func (e *returnEnv) in(t *testing.T) *returnEnv {
	db, sub := *e.liveDB, *e
	db.t, sub.liveDB = t, &db
	return &sub
}

// block is an allocation as the approval answered it.
type block struct{ id, supernet, prefix string }

// approve gives org a /28 from the pool.
func (e *returnEnv) approve(org uuid.UUID, pool string) block {
	e.t.Helper()
	req := newRequest(e.t, e.lir, e.asks, org, pool)
	a := call(e.t, e.lir, "POST", "/requests/"+req+"/approve", e.nic, "", 200)["allocation"].(map[string]any)
	return block{a["id"].(string), a["tenant_supernet_id"].(string), a["prefix"].(string)}
}

func (e *returnEnv) askReturn(b block) {
	e.t.Helper()
	call(e.t, e.lir, "POST", "/allocations/"+b.id+"/return-request", e.nic, `{"reason":"done"}`, 200)
}

func (e *returnEnv) confirm(b block) *httptest.ResponseRecorder {
	return send(e.lir, "POST", "/api/v1/lir/allocations/"+b.id+"/return-confirm", e.nic, "")
}

func (e *returnEnv) move(b block) *httptest.ResponseRecorder {
	fabric := scan[string](e.liveDB, `SELECT id::text FROM fabrics WHERE slug = 'test'`)
	vrf := scan[string](e.liveDB, `SELECT id::text FROM vrfs WHERE fabric_id = $1 AND is_default`, fabric)
	return send(e.ipam, "POST", "/api/v1/ipam/supernets/"+b.supernet+"/move", e.nic, `{"fabric_id":"`+fabric+`","vrf_id":"`+vrf+`"}`)
}

func (e *returnEnv) deleteSupernet(b block) *httptest.ResponseRecorder {
	return send(e.ipam, "DELETE", "/api/v1/ipam/supernets/"+b.supernet, e.nic, "")
}

func (e *returnEnv) want(what string, rec *httptest.ResponseRecorder, code int, detail string) {
	e.t.Helper()
	if rec.Code != code || detail != "" && strings.TrimSpace(rec.Body.String()) != `{"detail":"`+detail+`"}` {
		e.t.Fatalf("%s: %d %s, want %d %s", what, rec.Code, rec.Body, code, detail)
	}
}

// state is everything a return can change.
func (e *returnEnv) state() string {
	return scan[string](e.liveDB, `SELECT concat((SELECT string_agg(a::text, ';' ORDER BY id) FROM lir_allocations a),
		(SELECT string_agg(s::text, ';' ORDER BY id) FROM supernets s),
		(SELECT string_agg(r::text, ';' ORDER BY id) FROM lir_requests r),
		(SELECT count(*) FROM audit_log))`)
}

func (e *returnEnv) exists(b block) bool {
	return scan[bool](e.liveDB, `SELECT EXISTS (SELECT 1 FROM supernets WHERE id = $1)`, b.supernet)
}

const (
	addSubnet = `INSERT INTO subnets (id, supernet_id, fabric_id, vrf_id, prefix) SELECT gen_random_uuid(), id, fabric_id, vrf_id, prefix FROM supernets WHERE id = $1`
	addChild  = `INSERT INTO supernets (id, fabric_id, vrf_id, prefix, parent_supernet_id) SELECT gen_random_uuid(), fabric_id, vrf_id, prefix, id FROM supernets WHERE id = $1`
	// Allocations of different owners with a common address.
	overlaps = `SELECT count(*) FROM lir_allocations x JOIN lir_allocations y ON y.id > x.id AND y.prefix && x.prefix WHERE x.status <> 'returned' AND y.status <> 'returned'`
)

func TestReturnReleasesBlock_Live(t *testing.T) {
	e := newReturnEnv(t, "10.20.0.0/24")
	orgA, orgB := e.organization("Org A"), e.organization("Org B")
	pool := newPool(t, e.lir, e.nic, "p", e.sources...)
	for name, moved := range map[string]bool{"landing fabric": false, "moved": true} {
		t.Run(name, func(t *testing.T) {
			e := e.in(t)
			b := e.approve(orgA, pool)
			if moved {
				e.want("move", e.move(b), 200, "")
			}
			e.exec(`UPDATE lir_allocations SET arin_status = 'registered', arin_net_handle = 'NET-X' WHERE id = $1`, b.id)
			e.askReturn(b)
			// All columns but those a return sets.
			const history = `SELECT (to_jsonb(a) - ARRAY['status', 'returned_at', 'returned_by_user_id', 'arin_status', 'updated_at'])::text FROM lir_allocations a WHERE id = $1`
			before := scan[string](e.liveDB, history, b.id)
			rec := e.confirm(b)
			e.want("confirm", rec, 200, "")
			var out map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out["status"] != "returned" || out["arin_status"] != "removing" || out["tenant_supernet_id"] != b.supernet {
				t.Errorf("answer %v", out)
			}
			if after := scan[string](e.liveDB, history, b.id); after != before {
				t.Errorf("history changed:\n%s\n%s", before, after)
			}
			if e.exists(b) {
				t.Error("the former tenant's supernet is still there")
			}
			e.want("read the supernet", send(e.ipam, "GET", "/api/v1/ipam/supernets/"+b.supernet, e.nic, ""), 404, "")
			if n := scan[int](e.liveDB, `SELECT count(*) FROM audit_log WHERE action = 'lir.allocation.return-confirm' AND target_id = $1
				AND success AND actor_user_id IS NOT NULL AND metadata_json->>'tenant_supernet' = 'deleted from IPAM' AND metadata_json->>'tenant_supernet_id' = $2
				AND metadata_json->>'prefix' = $3 AND metadata_json->>'organization_id' = $4`, b.id, b.supernet, b.prefix, orgA.String()); n != 1 {
				t.Errorf("%d matching audit rows, want 1", n)
			}
			// The range is free for the next one, though ARIN still lists it.
			next := e.approve(orgB, pool)
			if next.prefix != b.prefix || next.supernet == b.supernet {
				t.Errorf("next block %+v, want the range of %+v", next, b)
			}
			if n := scan[int](e.liveDB, `SELECT count(*) FROM supernets WHERE prefix = $1::cidr AND owner_organization_id IS NOT NULL`, b.prefix); n != 1 {
				t.Errorf("%d owned supernets with the range, want 1", n)
			}
			e.askReturn(next)
			e.want("confirm the second return", e.confirm(next), 200, "")
		})
	}
}

func TestReturnRefusedInUse_Live(t *testing.T) {
	e := newReturnEnv(t, "10.20.0.0/24")
	org := e.organization("Org")
	pool := newPool(t, e.lir, e.nic, "p", e.sources...)
	for name, tc := range map[string]struct{ add, clear string }{
		"subnet":         {addSubnet, `DELETE FROM subnets WHERE supernet_id = $1`},
		"child supernet": {addChild, `DELETE FROM supernets WHERE parent_supernet_id = $1`},
	} {
		t.Run(name, func(t *testing.T) {
			e := e.in(t)
			b := e.approve(org, pool)
			e.exec(`UPDATE lir_allocations SET arin_status = 'registered', arin_net_handle = 'NET-X' WHERE id = $1`, b.id)
			e.exec(tc.add, b.supernet)
			e.askReturn(b) // not refused yet
			before := e.state()
			for range 2 {
				e.want("confirm", e.confirm(b), 409, msgBlockInUse)
			}
			if e.state() != before {
				t.Error("the refused return changed something")
			}
			e.exec(tc.clear, b.supernet)
			e.want("confirm after clearing", e.confirm(b), 200, "")
			if e.exists(b) {
				t.Error("the supernet is still there")
			}
		})
	}
}

// waits runs f while tx is open, commits tx once f waits for it, and
// returns what f returned.
func waits[T any](e *returnEnv, what string, tx pgx.Tx, f func() T) T {
	e.t.Helper()
	done := make(chan T, 1)
	go func() { done <- f() }()
	e.eventually(what+" waits", func() bool {
		return scan[int](e.liveDB, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) == 1
	})
	if err := tx.Commit(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	return <-done
}

func TestReturnRaces_Live(t *testing.T) {
	e := newReturnEnv(t, "10.20.0.0/24")
	ctx := context.Background()
	org, user := e.organization("Org"), e.user(nil, uuid.Nil)
	pool := newPool(t, e.lir, e.nic, "p", e.sources...)
	begin := func(t *testing.T, p *pgxpool.Pool) pgx.Tx {
		t.Helper()
		tx, err := p.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		return tx
	}
	returning := func(e *returnEnv) block { b := e.approve(org, pool); e.askReturn(b); return b }
	// confirming is a return that is not committed yet.
	confirming := func(t *testing.T, b block) pgx.Tx {
		t.Helper()
		tx := begin(t, e.api)
		if _, err := dbq.New(tx).ConfirmReturnLirAllocation(ctx, dbq.ConfirmReturnLirAllocationParams{ID: uuid.MustParse(b.id), ReturnedByUserID: user}); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	confirm := func(b block) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder { return e.confirm(b) }
	}

	for name, insert := range map[string]string{"subnet": addSubnet, "child supernet": addChild} {
		t.Run(name+" first", func(t *testing.T) {
			e := e.in(t)
			b := returning(e)
			tx := begin(t, e.owner)
			if _, err := tx.Exec(ctx, insert, b.supernet); err != nil {
				t.Fatal(err)
			}
			e.want("confirm", waits(e, "confirm", tx, confirm(b)), 409, msgBlockInUse)
			if status := scan[string](e.liveDB, `SELECT status FROM lir_allocations WHERE id = $1`, b.id); status != "return_requested" || !e.exists(b) {
				t.Errorf("after the refusal: %s, supernet there: %v", status, e.exists(b))
			}
		})
		t.Run(name+" second", func(t *testing.T) {
			e := e.in(t)
			b := returning(e)
			err := waits(e, "insert", confirming(t, b), func() error { _, err := e.owner.Exec(ctx, insert, b.supernet); return err })
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
				t.Errorf("insert into a returned block: %v", err)
			}
			if e.exists(b) {
				t.Error("the supernet is still there")
			}
		})
	}

	t.Run("move first", func(t *testing.T) {
		e := e.in(t)
		b := returning(e)
		tx := begin(t, e.owner)
		q := dbq.New(tx)
		src, err := q.GetSupernetForMove(ctx, uuid.MustParse(b.supernet))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := q.MoveSupernet(ctx, dbq.MoveSupernetParams{ID: src.ID, ExpectedCurrentFabricID: src.CurrentFabricID,
			TargetFabricID: scan[uuid.UUID](e.liveDB, `SELECT fabric_id FROM supernets WHERE id = $1`, e.sources[0]),
			TargetVrfID:    scan[uuid.UUID](e.liveDB, `SELECT vrf_id FROM supernets WHERE id = $1`, e.sources[0])}); err != nil {
			t.Fatal(err)
		}
		e.want("confirm", waits(e, "confirm", tx, confirm(b)), 200, "")
		if e.exists(b) {
			t.Error("the moved supernet is still there")
		}
	})
	t.Run("move second", func(t *testing.T) {
		e := e.in(t)
		b := returning(e)
		rec := waits(e, "move", confirming(t, b), func() *httptest.ResponseRecorder { return e.move(b) })
		e.want("move", rec, 409, "supernet raced: it left the landing fabric or gained a child subnet; re-fetch and retry")
		if e.exists(b) {
			t.Error("the supernet is still there")
		}
	})
	t.Run("two confirms", func(t *testing.T) {
		e := e.in(t)
		b := returning(e)
		rec := waits(e, "confirm", confirming(t, b), confirm(b))
		e.want("second confirm", rec, 409, "allocation raced out of 'return_requested'; re-fetch and retry")
		if n := scan[int](e.liveDB, `SELECT count(*) FROM audit_log WHERE action = 'lir.allocation.return-confirm' AND target_id = $1`, b.id); n != 0 {
			t.Errorf("%d audit rows for the confirm that lost", n)
		}
	})
	t.Run("approval during a confirm", func(t *testing.T) {
		e := e.in(t)
		b := returning(e)
		tx := confirming(t, b)
		if got := e.approve(org, pool); got.prefix == b.prefix {
			t.Errorf("%s given out before its return was committed", got.prefix)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if got := e.approve(org, pool); got.prefix != b.prefix {
			t.Errorf("next block %s, want the returned %s", got.prefix, b.prefix)
		}
	})
}

// service is the LIR API on its own pool of conns connections, as dcim_lir.
// The database's default isolation level is one that would hide the
// approval before the lock.
func (e *returnEnv) service(conns int32, wrap func(httpx.Database) httpx.Database) http.Handler {
	e.t.Helper()
	cfg, err := pgxpool.ParseConfig(e.dsn)
	if err != nil {
		e.t.Fatal(err)
	}
	cfg.MaxConns = conns
	cfg.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE dcim_lir")
		return err
	}
	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(p.Close)
	db := wrap(httpx.NameRequests(p))
	return newRouter(p.Ping, defaultClientIP, mustAuth(e.t, dbq.New(db)), lir.NewHandler(db))
}

func unwrapped(db httpx.Database) httpx.Database { return db }

func TestApprovalRace_Live(t *testing.T) {
	const approvals = 8
	for name, tc := range map[string]struct {
		sources []string
		pools   int
	}{
		"one pool":                        {[]string{"10.20.0.0/24"}, 1},
		"two pools whose sources overlap": {[]string{"10.20.0.0/24", "10.20.0.0/25"}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			e := newReturnEnv(t, tc.sources...)
			ctx := context.Background()
			var pools, requests []string
			for i := range tc.pools {
				pools = append(pools, newPool(t, e.lir, e.nic, fmt.Sprintf("p%d", i), e.sources[i]))
			}
			for i := range approvals {
				requests = append(requests, newRequest(t, e.lir, e.asks, e.organization(fmt.Sprintf("Org %d", i)), pools[i%len(pools)]))
			}
			// Fewer connections than approvals: one that needed a second
			// connection while the others wait for the lock would never end.
			const conns = 3
			h := e.service(conns, unwrapped)
			gate, err := e.owner.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = gate.Rollback(ctx) }()
			if err := dbq.New(gate).LockLirApprovals(ctx); err != nil {
				t.Fatal(err)
			}
			done := make(chan *httptest.ResponseRecorder, approvals)
			for _, id := range requests {
				go func() { done <- send(h, "POST", "/api/v1/lir/requests/"+id+"/approve", e.nic, "") }()
			}
			e.eventually("approvals wait on every connection", func() bool {
				return scan[int](e.liveDB, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event = 'advisory'`) == conns
			})
			if err := gate.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			for range approvals {
				if rec := <-done; rec.Code != 200 {
					t.Errorf("approve: %d %s", rec.Code, rec.Body)
				}
			}
			if n := scan[int](e.liveDB, `SELECT count(*) FROM lir_allocations`); n != approvals {
				t.Errorf("%d allocations, want %d", n, approvals)
			}
			if n := scan[int](e.liveDB, overlaps); n != 0 {
				t.Errorf("%d pairs of allocations overlap", n)
			}
		})
	}
}

// lostCommit is a database whose transactions fail at the commit.
type lostCommit struct{ httpx.Database }

func (d lostCommit) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := d.Database.BeginTx(ctx, opts)
	return lostCommitTx{tx}, err
}

type lostCommitTx struct{ pgx.Tx }

func (tx lostCommitTx) Commit(ctx context.Context) error {
	return errors.Join(errors.New("connection lost"), tx.Rollback(ctx))
}

// An approval whose commit fails says so, once, and leaves no trace. One
// connection is enough for an approval.
func TestApprovalCommitFails_Live(t *testing.T) {
	e := newReturnEnv(t, "10.20.0.0/24")
	pool := newPool(t, e.lir, e.nic, "p", e.sources...)
	req := newRequest(t, e.lir, e.asks, e.organization("Org"), pool)
	before := e.state()
	path := "/api/v1/lir/requests/" + req + "/approve"
	e.want("approve", send(e.service(1, func(db httpx.Database) httpx.Database { return lostCommit{db} }), "POST", path, e.nic, ""), 500, "internal error")
	if e.state() != before {
		t.Error("the failed approval changed something or left an audit row")
	}
	e.want("approve again", send(e.service(1, unwrapped), "POST", path, e.nic, ""), 200, "")
}

// report runs one of the upgrade queries and returns its rows. One that
// takes longer than reportTimeout fails.
func (e *returnEnv) report(file string) []map[string]any {
	e.t.Helper()
	query, err := os.ReadFile(file)
	if err != nil {
		e.t.Fatal(err)
	}
	ctx := context.Background()
	tx, err := e.owner.Begin(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout = %d", reportTimeout.Milliseconds())); err != nil {
		e.t.Fatal(err)
	}
	rows, err := tx.Query(ctx, string(query))
	if err != nil {
		e.t.Fatalf("%s: %v", file, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToMap)
	if err != nil {
		e.t.Fatalf("%s: %v", file, err)
	}
	return out
}

// returnTheOldWay leaves the tenant's supernet behind, as before migration 00072.
func (e *returnEnv) returnTheOldWay(b block) {
	e.t.Helper()
	e.askReturn(b)
	e.exec(`ALTER TABLE lir_allocations DISABLE TRIGGER lir_allocation_returned`)
	e.want("confirm the old way", e.confirm(b), 200, "")
	e.exec(`ALTER TABLE lir_allocations ENABLE TRIGGER lir_allocation_returned`)
	if !e.exists(b) {
		e.t.Fatal("the supernet is gone; the setup does not match the old behaviour")
	}
}

func id(v any) string { return uuid.UUID(v.([16]byte)).String() }

func TestReturnedBeforeFix_Live(t *testing.T) {
	e := newReturnEnv(t, "10.20.0.0/24", "10.30.0.0/24")
	orgA, orgB := e.organization("Org A"), e.organization("Org B")
	first := newPool(t, e.lir, e.nic, "first", e.sources[0])
	second := newPool(t, e.lir, e.nic, "second")
	old := e.approve(orgA, first)
	e.returnTheOldWay(old)

	b := e.approve(orgB, first)
	if b.prefix == old.prefix {
		t.Fatalf("%s given out while the former tenant's supernet has it", b.prefix)
	}
	// A source with only returned allocations can move to another pool.
	e.askReturn(b)
	e.want("confirm", e.confirm(b), 200, "")
	call(t, e.lir, "DELETE", "/pools/"+first+"/supernets/"+e.sources[0].String(), e.nic, "", 204)
	call(t, e.lir, "POST", "/pools/"+second+"/supernets", e.nic, `{"supernet_id":"`+e.sources[0].String()+`"}`, 204)
	if b = e.approve(orgB, second); b.prefix == old.prefix {
		t.Fatalf("%s given out from the other pool", b.prefix)
	}

	// The reports. b is next to old, so the ranges do not overlap.
	e.exec(addSubnet, old.supernet)
	rows := e.report(returnedBlocksQuery)
	if len(rows) != 1 || id(rows[0]["allocation"]) != old.id || id(rows[0]["supernet"]) != old.supernet ||
		rows[0]["organization"] != "Org A" || fmt.Sprint(rows[0]["prefix"]) != old.prefix || rows[0]["returned_at"] == nil ||
		rows[0]["fabric"] != scan[string](e.liveDB, `SELECT name FROM fabrics WHERE slug = 'lir-unassigned'`) ||
		rows[0]["subnets"] != int64(1) || rows[0]["child_supernets"] != int64(0) {
		t.Errorf("returned blocks: %v", rows)
	}
	if rows := e.report(rangesHeldTwiceQuery); len(rows) != 0 {
		t.Errorf("ranges held twice: %v, want none", rows)
	}
	// What the old code did: the same range for the next organization.
	twin := e.approve(orgB, second)
	e.exec(`UPDATE lir_allocations SET prefix = $2::cidr WHERE id = $1`, twin.id, old.prefix)
	e.exec(`UPDATE supernets SET prefix = $2::cidr WHERE id = $1`, twin.supernet, old.prefix)
	rows = e.report(rangesHeldTwiceQuery)
	if len(rows) != 1 {
		t.Fatalf("ranges held twice: %v, want one pair", rows)
	}
	var pair []string
	for _, n := range []string{"_1", "_2"} {
		pair = append(pair, fmt.Sprint(id(rows[0]["allocation"+n]), id(rows[0]["organization"+n]), rows[0]["prefix"+n], rows[0]["status"+n]))
	}
	want := []string{fmt.Sprint(old.id, orgA, old.prefix, "returned"), fmt.Sprint(twin.id, orgB, old.prefix, "active")}
	slices.Sort(pair)
	slices.Sort(want)
	if !slices.Equal(pair, want) {
		t.Errorf("pair %v, want %v", pair, want)
	}
	// Here the new holder gives its block back.
	e.askReturn(twin)
	e.want("confirm", e.confirm(twin), 200, "")

	// A person deletes the old supernet, once it is clear.
	e.want("delete with a subnet", e.deleteSupernet(old), 409, "supernet still has subnets; remove them first")
	e.exec(`DELETE FROM subnets WHERE supernet_id = $1`, old.supernet)
	e.want("delete", e.deleteSupernet(old), 204, "")
	if n := scan[int](e.liveDB, `SELECT count(*) FROM audit_log WHERE action LIKE '%supernet.delete' AND target_id = $1`, old.supernet); n != 1 {
		t.Errorf("%d audit rows for the delete, want 1", n)
	}
	for _, q := range []string{returnedBlocksQuery, rangesHeldTwiceQuery} {
		if rows := e.report(q); len(rows) != 0 {
			t.Errorf("%s after the repair: %v", q, rows)
		}
	}
	if got := e.approve(orgB, second); got.prefix != old.prefix {
		t.Errorf("next block %s, want the freed %s", got.prefix, old.prefix)
	}
}

// slowRangesHeldTwice is the obvious form of rangesHeldTwiceQuery. It
// compares every pair in a VRF, which takes minutes for a large registry.
const slowRangesHeldTwice = `WITH held AS (
    SELECT a.id, a.organization_id, a.prefix, a.status, src.vrf_id
    FROM lir_allocations a JOIN supernets src ON src.id = a.pool_supernet_id
    WHERE a.status <> 'returned'
       OR EXISTS (SELECT 1 FROM supernets t WHERE t.id = a.tenant_supernet_id))
SELECT x.id AS allocation_1, x.organization_id AS organization_1, x.prefix AS prefix_1, x.status AS status_1,
       y.id AS allocation_2, y.organization_id AS organization_2, y.prefix AS prefix_2, y.status AS status_2
FROM held x JOIN held y ON y.vrf_id = x.vrf_id AND y.id > x.id AND y.prefix && x.prefix`

// The report finds the pairs the obvious query finds. Both reports are quick
// enough for a large registry, also when the planner takes it for empty.
func TestRangesHeldTwice_Live(t *testing.T) {
	e := newReturnEnv(t)
	ctx := context.Background()
	user, pool, fabric := e.user(nil, uuid.Nil), uuid.New(), uuid.New()
	orgs := []uuid.UUID{e.organization("Org A"), e.organization("Org B")}
	e.exec(`INSERT INTO lir_pools (id, name, slug, ip_family, min_prefix_length, max_prefix_length) VALUES ($1, 'P', 'p', 4, 8, 32)`, pool)
	e.exec(`INSERT INTO fabrics (id, name, slug, recursive_engine) VALUES ($1, 'F', 'f', 'coredns')`, fabric)
	var sources []uuid.UUID // one in each VRF
	for i := range 3 {
		vrf, source := uuid.New(), uuid.New()
		e.exec(`INSERT INTO vrfs (id, fabric_id, name, is_default) VALUES ($1, $2, $3, FALSE)`, vrf, fabric, fmt.Sprint("v", i))
		e.exec(`INSERT INTO supernets (id, fabric_id, vrf_id, prefix) VALUES ($1, $2, $3, '10.0.0.0/8')`, source, fabric, vrf)
		sources = append(sources, source)
	}
	// Statistics only where the test makes them.
	e.exec(`ALTER TABLE lir_allocations SET (autovacuum_enabled = false)`)
	// fill replaces all allocations by n that take their values from next.
	// The table is analyzed before the load is committed, as autovacuum can
	// do: the statistics then say that it has pages, but no rows.
	fill := func(n int, next func(i int) (prefix netip.Prefix, status string, source uuid.UUID)) {
		t.Helper()
		e.exec(`TRUNCATE lir_allocations, lir_requests`)
		var requests, allocations [][]any
		for i := range n {
			prefix, status, source := next(i)
			request, org := uuid.New(), orgs[i%2]
			requests = append(requests, []any{request, org, user, int16(4), int16(28), "x"})
			allocations = append(allocations, []any{uuid.New(), request, org, pool, source, uuid.New(), prefix, user, status})
		}
		tx, err := e.owner.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, c := range []struct {
			table   string
			columns []string
			rows    [][]any
		}{
			{"lir_requests", []string{"id", "organization_id", "requester_user_id", "ip_family", "prefix_length", "justification"}, requests},
			{"lir_allocations", []string{"id", "request_id", "organization_id", "pool_id", "pool_supernet_id", "tenant_supernet_id", "prefix", "allocated_by_user_id", "status"}, allocations},
		} {
			if _, err := tx.CopyFrom(ctx, pgx.Identifier{c.table}, c.columns, pgx.CopyFromRows(c.rows)); err != nil {
				t.Fatal(err)
			}
		}
		e.exec(`ANALYZE lir_allocations`) // on another connection
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Few addresses, so that ranges repeat and nest, in both families.
	rnd := rand.New(rand.NewPCG(1, 2))
	fill(1200, func(int) (netip.Prefix, string, uuid.UUID) {
		addr, length := netip.AddrFrom4([4]byte{10, byte(rnd.IntN(64)), byte(rnd.IntN(256)), byte(rnd.IntN(256))}), 10+rnd.IntN(23)
		if rnd.IntN(2) == 0 {
			addr, length = netip.AddrFrom16([16]byte{0x20, 1, 0xd, 0xb8, 0, byte(rnd.IntN(64)), byte(rnd.IntN(256)), 15: byte(rnd.IntN(256))}), 36+rnd.IntN(93)
		}
		status := []string{"active", "return_requested", "returned"}[rnd.IntN(3)]
		return netip.PrefixFrom(addr, length).Masked(), status, sources[rnd.IntN(len(sources))]
	})
	// About half of the returned ones still have their supernet.
	e.exec(`INSERT INTO supernets (id, fabric_id, vrf_id, prefix) SELECT a.tenant_supernet_id, s.fabric_id, s.vrf_id, a.prefix
		FROM lir_allocations a JOIN supernets s ON s.id = a.pool_supernet_id WHERE a.status = 'returned' AND get_byte(uuid_send(a.id), 15) < 128`)
	rows, err := e.owner.Query(ctx, slowRangesHeldTwice)
	if err != nil {
		t.Fatal(err)
	}
	slow, err := pgx.CollectRows(rows, pgx.RowToMap)
	if err != nil {
		t.Fatal(err)
	}
	// text writes each pair with the smaller side first: the queries do not
	// agree on the order within a pair.
	text := func(rows []map[string]any) []string {
		var out []string
		for _, r := range rows {
			var sides []string
			for _, n := range []string{"_1", "_2"} {
				sides = append(sides, fmt.Sprint(id(r["allocation"+n]), id(r["organization"+n]), r["prefix"+n], r["status"+n]))
			}
			slices.Sort(sides)
			out = append(out, strings.Join(sides, " and "))
		}
		slices.Sort(out)
		return out
	}
	want, got := text(slow), text(e.report(rangesHeldTwiceQuery))
	if !slices.Equal(got, want) {
		t.Errorf("%d pairs, or other ones; want %d", len(got), len(want))
	}
	kinds := map[string]int{}
	for _, r := range slow {
		x, y := r["prefix_1"].(netip.Prefix), r["prefix_2"].(netip.Prefix)
		kinds[fmt.Sprintf("v4=%v same=%v", x.Addr().Is4(), x == y)]++
		if r["status_1"] == "returned" || r["status_2"] == "returned" {
			kinds["returned"]++
		}
	}
	if len(kinds) != 5 {
		t.Errorf("the data lacks a kind of pair: %v", kinds)
	}
	t.Logf("%d pairs: %v", len(want), kinds)

	// 40,000 in one VRF, every hundredth range given out twice.
	const n = 40_000
	fill(n, func(i int) (netip.Prefix, string, uuid.UUID) {
		if i%100 == 1 {
			i--
		}
		addr := netip.AddrFrom4([4]byte{10, byte(i >> 12), byte(i >> 4), byte(i << 4)})
		return netip.PrefixFrom(addr, 28+i%3), "active", sources[0]
	})
	if stats := scan[string](e.liveDB, `SELECT (relpages > 0) || ' ' || reltuples FROM pg_class WHERE oid = 'lir_allocations'::regclass`); stats != "true 0" {
		t.Fatalf("statistics: %s; want pages without rows, or this does not test the bad case", stats)
	}
	start := time.Now()
	if rows := e.report(rangesHeldTwiceQuery); len(rows) != n/100 {
		t.Errorf("%d pairs, want %d", len(rows), n/100)
	}
	t.Logf("%d allocations: %s", n, time.Since(start))

	// The other report, with all of them returned the old way and supernets
	// taken for empty too. The sources are committed before the allocations,
	// so here the catalog is changed by hand.
	fill(n, func(i int) (netip.Prefix, string, uuid.UUID) {
		return netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(i >> 12), byte(i >> 4), byte(i << 4)}), 28), "returned", sources[0]
	})
	e.exec(`ALTER TABLE supernets SET (autovacuum_enabled = false)`)
	e.exec(`INSERT INTO supernets (id, fabric_id, vrf_id, prefix) SELECT a.tenant_supernet_id, s.fabric_id, s.vrf_id, a.prefix
		FROM lir_allocations a JOIN supernets s ON s.id = a.pool_supernet_id`)
	e.exec(`ANALYZE supernets`) // for relpages
	e.exec(`UPDATE pg_class SET reltuples = 0 WHERE oid = 'supernets'::regclass`)
	e.exec(`DELETE FROM pg_statistic WHERE starelid = 'supernets'::regclass`)
	if n := scan[int](e.liveDB, `SELECT count(*) FROM pg_class WHERE oid IN ('lir_allocations'::regclass, 'supernets'::regclass) AND relpages > 0 AND reltuples = 0`); n != 2 {
		t.Fatalf("%d of 2 tables have pages without rows, or this does not test the bad case", n)
	}
	start = time.Now()
	if rows := e.report(returnedBlocksQuery); len(rows) != n {
		t.Errorf("%d returned blocks, want %d", len(rows), n)
	}
	t.Logf("%d returned blocks: %s", n, time.Since(start))
}

// The upgrade note must carry the tested queries, each in a sql code block.
func TestReturnQueries_SameAsDocs(t *testing.T) {
	doc, err := os.ReadFile("../../../../docs/DEPLOYMENT.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{returnedBlocksQuery, rangesHeldTwiceQuery} {
		query, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(doc), "```sql\n"+strings.TrimSpace(string(query))+"\n```") {
			t.Errorf("docs/DEPLOYMENT.md does not have the query of %s", file)
		}
	}
}

func TestReleaseRights_Live(t *testing.T) {
	e := newReturnEnv(t, "10.20.0.0/24")
	ctx := context.Background()
	orgA, orgB := e.organization("Org A"), e.organization("Org B")
	pool := newPool(t, e.lir, e.nic, "p", e.sources...)
	b := e.approve(orgA, pool)
	code := func(err error) string {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			return pgErr.Code
		}
		return fmt.Sprint(err)
	}

	_, err := e.api.Exec(ctx, `DELETE FROM supernets WHERE id = $1`, b.supernet)
	if code(err) != pgInsufficientPrivilege {
		t.Errorf("dcim_lir deletes a supernet: %v", err)
	}
	tx, err := e.api.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE mine (id uuid, tenant_supernet_id uuid, organization_id uuid)`); err != nil {
		t.Fatal(err) // else the next check proves nothing
	}
	_, err = tx.Exec(ctx, `CREATE TRIGGER t AFTER INSERT ON mine FOR EACH ROW EXECUTE FUNCTION public.lir_release_tenant_supernet()`)
	if code(err) != pgInsufficientPrivilege {
		t.Errorf("dcim_lir uses the function on its own table: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	// Nobody deletes a block that is held, whether or not its return was asked for.
	for _, status := range []string{"active", "return_requested"} {
		if status == "return_requested" {
			e.askReturn(b)
		}
		_, err = e.owner.Exec(ctx, `DELETE FROM supernets WHERE id = $1`, b.supernet)
		if code(err) != "23503" {
			t.Errorf("%s: the owner deletes a held supernet: %v", status, err)
		}
		e.want(status+": delete through the API", e.deleteSupernet(b), 409, msgRelated)
	}

	// A supernet that was given to someone else by hand is not theirs to release.
	e.exec(`UPDATE supernets SET owner_organization_id = $2 WHERE id = $1`, b.supernet, orgB)
	before := e.state()
	logs := captureLog(t)
	e.want("confirm with another owner", e.confirm(b), 500, "internal error")
	if e.state() != before {
		t.Error("the failed return changed something")
	}
	if !strings.Contains(logs.String(), "lir_release_tenant_supernet") {
		t.Errorf("the log does not name the cause: %s", logs)
	}
	e.exec(`UPDATE supernets SET owner_organization_id = $2 WHERE id = $1`, b.supernet, orgA)
	e.want("confirm", e.confirm(b), 200, "")
}

func TestReturnMigrationDown_Live(t *testing.T) {
	e := newReturnEnv(t, "10.20.0.0/24")
	ctx := context.Background()
	org := e.organization("Org")
	pool := newPool(t, e.lir, e.nic, "p", e.sources...)
	held, gone := e.approve(org, pool), e.approve(org, pool)
	e.askReturn(gone)
	e.want("confirm", e.confirm(gone), 200, "")

	sqlDB, err := sql.Open("pgx", e.dsn) // newLiveDB has set goose up
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	objects := func() int {
		return scan[int](e.liveDB, `SELECT (SELECT count(*) FROM pg_trigger WHERE tgname IN ('lir_allocation_returned', 'lir_supernet_held'))
			+ (SELECT count(*) FROM pg_proc WHERE proname IN ('lir_release_tenant_supernet', 'lir_keep_held_supernet'))`)
	}
	foreignKey := func() bool {
		return scan[bool](e.liveDB, `SELECT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'lir_allocations_tenant_supernet_id_fkey')`)
	}
	refusesDelete := func(when string) {
		t.Helper()
		var pgErr *pgconn.PgError
		if _, err := e.owner.Exec(ctx, `DELETE FROM supernets WHERE id = $1`, held.supernet); !errors.As(err, &pgErr) || pgErr.Code != "23503" {
			t.Errorf("%s: delete of a held supernet: %v", when, err)
		}
	}
	if objects() != 4 || foreignKey() {
		t.Errorf("up: %d of 4 objects, foreign key %v", objects(), foreignKey())
	}
	refusesDelete("up")
	if err := goose.DownToContext(ctx, sqlDB, "migrations", 71); err != nil {
		t.Fatal(err)
	}
	if objects() != 0 || !foreignKey() {
		t.Errorf("down: %d objects left, foreign key %v", objects(), foreignKey())
	}
	refusesDelete("down")
	// The worker still updates the returned row, whose supernet is gone.
	e.exec(`UPDATE lir_allocations SET arin_status = 'removed', updated_at = NOW() WHERE id = $1`, gone.id)
	// This service on the old schema: the supernet stays, its range is taken.
	e.askReturn(held)
	e.want("confirm on the old schema", e.confirm(held), 200, "")
	if !e.exists(held) {
		t.Error("the old schema released the supernet")
	}
	if got := scan[string](e.liveDB, `SELECT metadata_json->>'tenant_supernet' FROM audit_log WHERE action = 'lir.allocation.return-confirm' AND target_id = $1`, held.id); got != "still in IPAM" {
		t.Errorf("audit row on the old schema: supernet %q", got)
	}
	if got := e.approve(org, pool); got.prefix != gone.prefix {
		t.Errorf("next block %s, want %s", got.prefix, gone.prefix)
	}
	if err := goose.UpContext(ctx, sqlDB, "migrations"); err != nil {
		t.Fatal(err)
	}
	if objects() != 4 || foreignKey() {
		t.Errorf("up again: %d of 4 objects, foreign key %v", objects(), foreignKey())
	}
	last := e.approve(org, pool)
	e.askReturn(last)
	e.want("confirm after up", e.confirm(last), 200, "")
	if e.exists(last) {
		t.Error("the supernet is still there")
	}
}
