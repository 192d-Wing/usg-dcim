package main

import (
	"context"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

const liveSeed = `
INSERT INTO regions (id, name, code) VALUES (md5('r')::uuid, 'R', 'R');
INSERT INTO sites (id, region_id, name, code, lifecycle_state, metadata_json) VALUES (md5('s')::uuid, md5('r')::uuid, 'S', 'S', 'active', '{}');
INSERT INTO assets (id, site_id, name, kind, lifecycle_state, metadata_json) VALUES (md5('a')::uuid, md5('s')::uuid, 'a', 'server', 'active', '{}');
INSERT INTO collectors (id, site_id, name, status, enabled, capabilities, last_seen_at, buffered_samples)
VALUES (md5('c')::uuid, md5('s')::uuid, 'c', 'healthy', true, '{}', now(), 0);
INSERT INTO alert_rules (id, name, metric, operator, threshold, duration_seconds, severity, site_scope_id, asset_filter_json, enabled)
VALUES (md5('rule')::uuid, 'hot', 'temp', '>', 50, 3600, 'major', md5('s')::uuid, '{}', true);
`

// notifications records what the engine queues, in place of a Redis server.
type notifications []string

func (n *notifications) DialHook(next redis.DialHook) redis.DialHook { return next }
func (n *notifications) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (n *notifications) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		raw, _ := cmd.Args()[2].([]byte)
		kind := "resolve"
		if strings.Contains(string(raw), `"fire"`) {
			kind = "fire"
		}
		*n = append(*n, kind)
		return nil
	}
}

type liveEnv struct {
	*engine
	t      *testing.T
	queued notifications
}

// newLiveEnv creates a migrated database on the server named by
// DCIM_PG_TEST_DSN (TimescaleDB, superuser) and drops it afterwards.
func newLiveEnv(t *testing.T) *liveEnv {
	t.Helper()
	base := os.Getenv("DCIM_PG_TEST_DSN")
	if base == "" {
		t.Skip("DCIM_PG_TEST_DSN not set")
	}
	ctx := context.Background()
	server, err := pgxpool.New(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	name := "magpie_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := server.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := server.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	c := server.Config().ConnConfig
	dsn := "postgres://" + c.User + ":" + c.Password + "@" + net.JoinHostPort(c.Host, strconv.Itoa(int(c.Port))) + "/" + name

	migrate := exec.Command("go", "run", "./cmd/otter-go-migrate", "-cmd", "up")
	migrate.Dir = "../otter-go"
	migrate.Env = append(os.Environ(), "DCIM_POSTGRES_DSN="+dsn)
	if out, err := migrate.CombinedOutput(); err != nil {
		t.Fatalf("migrate: %v\n%s", err, out)
	}
	pg, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pg.Close)
	e := &liveEnv{t: t}
	rdb := redis.NewClient(&redis.Options{})
	rdb.AddHook(&e.queued)
	t.Cleanup(func() { _ = rdb.Close() })
	e.engine = &engine{pg: pg, rdb: rdb, log: slog.New(slog.DiscardHandler),
		cfg: config{collectorStaleSecs: 600, maxConcurrentRules: 1}}
	e.exec(liveSeed)
	return e
}

func (e *liveEnv) exec(sql string) {
	e.t.Helper()
	if _, err := e.pg.Exec(context.Background(), sql); err != nil {
		e.t.Fatal(err)
	}
}

// expect runs fn once and compares the alerts, in the order they were
// created, and all notifications so far.
func (e *liveEnv) expect(step string, fn func(context.Context), states, queued string) {
	e.t.Helper()
	fn(context.Background())
	var got string
	if err := e.pg.QueryRow(context.Background(),
		`SELECT COALESCE(string_agg(state::text, ' ' ORDER BY first_seen_at), '') FROM alerts`).Scan(&got); err != nil {
		e.t.Fatal(err)
	}
	if got != states {
		e.t.Errorf("%s: alerts = %q, want %q", step, got, states)
	}
	if q := strings.Join(e.queued, " "); q != queued {
		e.t.Errorf("%s: notifications = %q, want %q", step, q, queued)
	}
}

func (e *liveEnv) lastSeen() (at time.Time) {
	e.t.Helper()
	if err := e.pg.QueryRow(context.Background(), `SELECT max(last_seen_at) FROM alerts`).Scan(&at); err != nil {
		e.t.Fatal(err)
	}
	return at
}

const acknowledge = `UPDATE alerts SET state = 'acknowledged', acked_by = 'me', acked_at = now() WHERE state = 'firing'`

// An acknowledged alert is still open: the same problem raises no second
// alert, and the end of it resolves the alert.
func TestAcknowledgedRuleAlert_Live(t *testing.T) {
	e := newLiveEnv(t)
	reading := func(value string) {
		e.exec(`DELETE FROM telemetry_samples;
			INSERT INTO telemetry_samples (ts, site_id, asset_id, collector_id, batch_id, seq, metric, value, received_at)
			VALUES (now(), md5('s')::uuid, md5('a')::uuid, md5('c')::uuid, 'b', 1, 'temp', ` + value + `, now())`)
	}
	reading("90")
	e.expect("too hot", e.evaluateRules, "firing", "fire")
	e.exec(acknowledge)
	seen := e.lastSeen()
	e.expect("still too hot", e.evaluateRules, "acknowledged", "fire")
	if !e.lastSeen().After(seen) {
		t.Error("last_seen_at of the acknowledged alert did not move")
	}
	reading("20")
	e.expect("cooled down", e.evaluateRules, "resolved", "fire resolve")
	reading("90")
	e.expect("too hot again", e.evaluateRules, "resolved firing", "fire resolve fire")
}

// The same for a collector that stops reporting, which also has to resolve
// when the collector is back, acknowledged or not.
func TestCollectorDownAlert_Live(t *testing.T) {
	e := newLiveEnv(t)
	silent := `UPDATE collectors SET last_seen_at = now() - interval '1 hour'`
	back := `UPDATE collectors SET last_seen_at = now(), status = 'healthy'`
	e.expect("reporting", e.sweepCollectors, "", "")
	e.exec(silent)
	e.expect("silent", e.sweepCollectors, "firing", "fire")
	e.exec(acknowledge)
	seen := e.lastSeen()
	e.expect("still silent", e.sweepCollectors, "acknowledged", "fire")
	if !e.lastSeen().After(seen) {
		t.Error("last_seen_at of the acknowledged alert did not move")
	}
	e.exec(back)
	e.expect("back", e.sweepCollectors, "resolved", "fire resolve")
	e.expect("still back", e.sweepCollectors, "resolved", "fire resolve")
	e.exec(silent)
	e.expect("silent again", e.sweepCollectors, "resolved firing", "fire resolve fire")
	e.exec(back)
	e.expect("back without acknowledgement", e.sweepCollectors, "resolved resolved", "fire resolve fire resolve")
}
