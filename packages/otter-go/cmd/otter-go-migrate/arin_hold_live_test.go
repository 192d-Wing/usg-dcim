package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/lir"
	"github.com/usg-dcim/packages/otter-go/internal/lir/arin"
)

// fakeArin is a local Reg-RWS stand-in that records request methods.
type fakeArin struct {
	mu      sync.Mutex
	handler http.HandlerFunc
	methods []string
}

func (f *fakeArin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	f.mu.Lock()
	f.methods = append(f.methods, r.Method)
	h := f.handler
	f.mu.Unlock()
	h(w, r)
}

func (f *fakeArin) respond(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handler = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func (f *fakeArin) calls() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.methods, " ")
}

// TestArinHold_Live runs the ARIN worker with the real claim, mark and
// reset queries. It lives here for the migrated throwaway database.
func TestArinHold_Live(t *testing.T) {
	ctx := context.Background()
	dsn := emptyDatabase(t)
	migrateUp(t, dsn)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	q := dbq.New(pool)
	registry := &fakeArin{}
	srv := httptest.NewServer(registry)
	defer srv.Close()
	client := arin.NewClient(arin.Config{Endpoint: srv.URL, APIKey: "test-only", Enabled: true}, nil)
	worker := arin.NewWorker(pool, q, slog.New(slog.DiscardHandler))

	api := chi.NewRouter()
	api.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Capabilities: []string{"*"}, Label: "test"})))
		})
	})
	(&lir.Handler{Q: q, Audit: q}).Mount(api)
	retry := func(id uuid.UUID) (int, string) {
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, httptest.NewRequest("POST", "/lir/allocations/"+id.String()+"/arin/retry", nil))
		return rec.Code, rec.Body.String()
	}

	// seed leaves exactly one allocation, due for the given direction.
	seed := func(t *testing.T, remove bool) uuid.UUID {
		t.Helper()
		id, org, poolID := uuid.New(), uuid.New(), uuid.New()
		status, handle := "pending", (*string)(nil)
		if remove {
			h := "NET-1"
			status, handle = "removing", &h
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, s := range []struct {
			sql  string
			args []any
		}{
			// Skips the foreign keys to requests, supernets and users,
			// which the claim queries don't read.
			{"SET LOCAL session_replication_role = replica", nil},
			{"DELETE FROM lir_allocations", nil},
			{`INSERT INTO organizations (id, name, address_line1, city, country, admin_poc_name,
			    admin_poc_email, tech_poc_name, tech_poc_email, abuse_poc_name, abuse_poc_email)
			  VALUES ($1, $2, '1 Main St', 'Town', 'US', 'A', 'a@example.test', 'T', 't@example.test',
			    'B', 'b@example.test')`, []any{org, org.String()}},
			{`INSERT INTO lir_pools (id, name, slug, ip_family, min_prefix_length, max_prefix_length,
			    arin_parent_net_handle)
			  VALUES ($1, $2, $2, 4, 20, 29, 'NET-PARENT')`, []any{poolID, poolID.String()}},
			{`INSERT INTO lir_allocations (id, request_id, organization_id, pool_id, pool_supernet_id,
			    tenant_supernet_id, prefix, allocated_by_user_id, arin_status, arin_net_handle)
			  VALUES ($1, gen_random_uuid(), $2, $3, gen_random_uuid(), gen_random_uuid(),
			    '192.0.2.0/28', gen_random_uuid(), $4, $5)`, []any{id, org, poolID, status, handle}},
		} {
			if _, err := tx.Exec(ctx, s.sql, s.args...); err != nil {
				t.Fatalf("%s: %v", s.sql, err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		registry.mu.Lock()
		registry.methods = nil
		registry.mu.Unlock()
		return id
	}
	// attempt offers the row to both directions, as a tick does, and
	// reports whether either claimed it.
	attempt := func(t *testing.T) bool {
		t.Helper()
		submitted, err := worker.ProcessOne(ctx, q, client)
		if err != nil {
			t.Fatal(err)
		}
		removed, err := worker.ProcessOneRemove(ctx, q, client)
		if err != nil {
			t.Fatal(err)
		}
		return submitted || removed
	}
	age := func(t *testing.T, id uuid.UUID, d time.Duration) {
		t.Helper()
		exec(t, "UPDATE lir_allocations SET arin_last_attempt_at = NOW() - make_interval(secs => $2) WHERE id = $1", id, d.Seconds())
	}
	want := func(t *testing.T, id uuid.UUID, status string, attempts int32) dbq.GetLirAllocationRow {
		t.Helper()
		a, err := q.GetLirAllocation(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if a.ArinStatus != status || a.ArinAttempts != attempts {
			t.Fatalf("status %s, attempts %d; want %s, %d", a.ArinStatus, a.ArinAttempts, status, attempts)
		}
		return a
	}

	for _, d := range []struct {
		name, method, queued, done string
		remove                     bool
	}{
		{"submit", "POST", "pending", "registered", false},
		{"remove", "DELETE", "removing", "removed", true},
	} {
		held := map[string]func(){
			"rejected": func() { registry.respond(400, "bad request") },
		}
		if !d.remove {
			held["2xx without a handle"] = func() { registry.respond(200, "<ticketedRequest/>") }
		}
		for name, fail := range held {
			t.Run(d.name+" held: "+name, func(t *testing.T) {
				id := seed(t, d.remove)
				fail()
				if !attempt(t) {
					t.Fatal("new row was not claimed")
				}
				if a := want(t, id, "failed", arin.MaxAttempts); a.ArinLastError == nil {
					t.Error("no error stored")
				}
				age(t, id, 10*365*24*time.Hour)
				if attempt(t) || registry.calls() != d.method {
					t.Fatalf("held row was claimed again; ARIN calls: %s", registry.calls())
				}
				if code, body := retry(id); code != http.StatusOK {
					t.Fatalf("manual retry = %d %s", code, body)
				}
				want(t, id, d.queued, 0)
				registry.respond(200, "<net><handle>NET-1</handle></net>")
				if !attempt(t) {
					t.Fatal("row was not claimed after a manual retry")
				}
				if got := registry.calls(); got != d.method+" "+d.method {
					t.Errorf("ARIN calls: %s", got)
				}
				want(t, id, d.done, 1)
			})
		}
		t.Run(d.name+" backoff", func(t *testing.T) {
			id := seed(t, d.remove)
			registry.respond(503, "down")
			for n := int32(1); n <= arin.MaxAttempts; n++ {
				if !attempt(t) {
					t.Fatalf("attempt %d was not claimed", n)
				}
				want(t, id, "failed", n)
				wait := arin.BackoffAfterAttempt(n)
				if n == arin.MaxAttempts {
					wait = 10 * 365 * 24 * time.Hour
				}
				age(t, id, wait-10*time.Second)
				if attempt(t) {
					t.Fatalf("claimed too early after attempt %d", n)
				}
				age(t, id, wait+time.Second)
			}
			if attempt(t) {
				t.Error("claimed after the last attempt")
			}
		})
	}

	// waitForLockWaiters returns once n sessions are blocked on a lock.
	waitForLockWaiters := func(t *testing.T, n int) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			var got int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got >= n {
				return
			}
		}
		t.Fatalf("no %d sessions waiting for a lock", n)
	}

	// The row stays 'failed' while the worker retries it, so an operator
	// can hit Retry in the middle of an attempt. The reset then waits for
	// the worker's row lock and must not undo the hold it finds.
	t.Run("manual retry during an attempt", func(t *testing.T) {
		id := seed(t, false)
		registry.respond(503, "down")
		attempt(t)
		want(t, id, "failed", 1)
		age(t, id, time.Hour)

		sent, answer := make(chan struct{}), make(chan struct{})
		registry.mu.Lock()
		registry.handler = func(w http.ResponseWriter, _ *http.Request) {
			close(sent)
			<-answer
			_, _ = io.WriteString(w, "<ticketedRequest/>")
		}
		registry.mu.Unlock()
		workerErr := make(chan error, 1)
		go func() { // the claim and the mark share a transaction, as in Run
			workerErr <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				_, err := worker.ProcessOne(ctx, dbq.New(tx), client)
				return err
			})
		}()
		<-sent
		retried := make(chan int, 1)
		go func() {
			code, body := retry(id)
			if code == http.StatusConflict && !strings.Contains(body, "changed") {
				t.Errorf("409 does not explain itself: %s", body)
			}
			retried <- code
		}()
		waitForLockWaiters(t, 1)
		close(answer)
		if err := <-workerErr; err != nil {
			t.Fatal(err)
		}
		if code := <-retried; code != http.StatusConflict {
			t.Errorf("manual retry = %d, want 409", code)
		}
		if a := want(t, id, "failed", arin.MaxAttempts); a.ArinLastError == nil || !strings.Contains(*a.ArinLastError, "check ARIN before retrying") {
			t.Errorf("the reason for the hold is gone: %v", a.ArinLastError)
		}
		registry.respond(200, "<net><handle>NET-1</handle></net>")
		if attempt(t); registry.calls() != "POST POST" {
			t.Errorf("held row was sent again; ARIN calls: %s", registry.calls())
		}
	})

	// Two clicks on Retry: exactly one may reset the row and be audited.
	t.Run("two manual retries at once", func(t *testing.T) {
		id := seed(t, false)
		registry.respond(400, "bad request")
		attempt(t)
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, "SELECT 1 FROM lir_allocations WHERE id = $1 FOR UPDATE", id); err != nil {
			t.Fatal(err)
		}
		codes := make(chan int, 2)
		for range 2 {
			go func() { code, _ := retry(id); codes <- code }()
		}
		waitForLockWaiters(t, 2) // both have read the held state
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if a, b := <-codes, <-codes; a+b != http.StatusOK+http.StatusConflict {
			t.Errorf("got %d and %d, want one 200 and one 409", a, b)
		}
		want(t, id, "pending", 0)
		var audited int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM audit_log WHERE action = 'lir.allocation.arin.retry' AND target_id = $1", id.String()).Scan(&audited); err != nil {
			t.Fatal(err)
		}
		if audited != 1 {
			t.Errorf("%d retries in the audit log, want 1", audited)
		}
		if code, _ := retry(id); code != http.StatusConflict {
			t.Errorf("retry of a pending row = %d, want 409", code)
		}
	})

	enable := func(t *testing.T) {
		t.Helper()
		for key, value := range map[string]string{
			arin.SettingEndpoint: `"` + srv.URL + `"`, arin.SettingAPIKey: `"test-only"`, arin.SettingEnabled: `true`,
		} {
			if err := q.UpsertSystemSetting(ctx, dbq.UpsertSystemSettingParams{Key: key, Value: []byte(value)}); err != nil {
				t.Fatal(err)
			}
		}
	}

	// A returned allocation must not be registered, and must not sit in
	// 'pending' for good either.
	for name, tc := range map[string]struct {
		set       string
		attempts  int32
		wantCalls string
		status    string
		text      []string
	}{
		"pending":          {"arin_status = 'pending'", 5, "", "failed", []string{"returned"}},
		"waiting to retry": {"arin_status = 'failed', arin_attempts = 2, arin_last_error = 'arin http 503'", 5, "", "failed", []string{"returned", "arin http 503"}},
		"held":             {"arin_status = 'failed', arin_attempts = 5, arin_last_error = 'check ARIN before retrying'", 5, "", "failed", []string{"check ARIN before retrying"}},
		"removal":          {"arin_status = 'removing', arin_net_handle = 'NET-1'", 1, "DELETE", "removed", nil},
	} {
		t.Run("returned allocation, "+name, func(t *testing.T) {
			id := seed(t, false)
			exec(t, "UPDATE lir_allocations SET status = 'returned', "+tc.set+" WHERE id = $1", id)
			registry.respond(200, "<net><handle>NET-1</handle></net>")
			// The claim and the reset must each refuse by themselves: a
			// return can be confirmed right before either runs.
			if tc.wantCalls == "" {
				if attempt(t) {
					t.Error("returned allocation was claimed")
				}
				a, err := q.GetLirAllocation(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				n, err := q.ResetArinJobForRetry(ctx, dbq.ResetArinJobForRetryParams{
					ID: id, SeenStatus: a.ArinStatus, SeenAttempts: a.ArinAttempts,
					SeenNetHandle: a.ArinNetHandle, SeenLastAttemptAt: a.ArinLastAttemptAt,
				})
				if err != nil || n != 0 {
					t.Errorf("reset of a returned allocation: %d rows, %v", n, err)
				}
			}
			enable(t)
			runCtx, stop := context.WithTimeout(ctx, 300*time.Millisecond)
			defer stop()
			worker.Run(runCtx) // one tick: the interval is 30 s
			if got := registry.calls(); got != tc.wantCalls {
				t.Errorf("ARIN calls: %q, want %q", got, tc.wantCalls)
			}
			a := want(t, id, tc.status, tc.attempts)
			for _, text := range tc.text {
				if a.ArinLastError == nil || !strings.Contains(*a.ArinLastError, text) {
					t.Errorf("stored error %v lacks %q", a.ArinLastError, text)
				}
			}
			if code, body := retry(id); code != http.StatusConflict {
				t.Errorf("manual retry = %d %s, want 409", code, body)
			}
			want(t, id, tc.status, tc.attempts)
		})
	}

	// Stopping the worker cancels its context in the middle of a call.
	// The hold must still reach the database.
	t.Run("stopped during a submit", func(t *testing.T) {
		id := seed(t, false)
		enable(t)
		runCtx, stop := context.WithCancel(ctx)
		defer stop()
		registry.mu.Lock()
		registry.handler = func(_ http.ResponseWriter, r *http.Request) {
			stop()
			<-r.Context().Done()
		}
		registry.mu.Unlock()
		worker.Run(runCtx) // returns once stopped
		if a := want(t, id, "failed", arin.MaxAttempts); a.ArinLastError == nil || !strings.Contains(*a.ArinLastError, "check ARIN before retrying") {
			t.Errorf("stored error = %v", a.ArinLastError)
		}
	})
}
