package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
)

// Everything here runs as the restricted role dcim_lir.

const (
	msgExists  = "a record with these values already exists"
	msgRelated = "a related record is missing, or other records still refer to this one"
	msgInUse   = "pool cannot be deleted: requests or allocations refer to it; disable it instead"
)

// refused sends a request that must be refused with exactly this answer.
func refused(t *testing.T, h http.Handler, method, path, authorization, body string, code int, detail string) {
	t.Helper()
	if got := call(t, h, method, path, authorization, body, code); got["detail"] != detail || len(got) != 1 {
		t.Errorf("%s %s: %v, want %q", method, path, got, detail)
	}
}

// network creates a fabric with a default VRF and one supernet per prefix.
func (db *liveDB) network(prefixes ...string) []uuid.UUID {
	fabric, vrf := uuid.New(), uuid.New()
	db.exec(`INSERT INTO fabrics (id, name, slug, recursive_engine) VALUES ($1, 'Test', 'test', 'coredns')`, fabric)
	db.exec(`INSERT INTO vrfs (id, fabric_id, name, is_default) VALUES ($1, $2, 'default', TRUE)`, vrf, fabric)
	var ids []uuid.UUID
	for _, p := range prefixes {
		id := uuid.New()
		db.exec(`INSERT INTO supernets (id, fabric_id, vrf_id, prefix) VALUES ($1, $2, $3, $4)`, id, fabric, vrf, p)
		ids = append(ids, id)
	}
	return ids
}

func newPool(t *testing.T, h http.Handler, nic, slug string, sources ...uuid.UUID) string {
	t.Helper()
	id := call(t, h, "POST", "/pools", nic, `{"name":"`+slug+`","slug":"`+slug+`","ip_family":4,"min_prefix_length":25,"max_prefix_length":30}`, 201)["id"].(string)
	for _, s := range sources {
		call(t, h, "POST", "/pools/"+id+"/supernets", nic, `{"supernet_id":"`+s.String()+`"}`, 204)
	}
	return id
}

func newRequest(t *testing.T, h http.Handler, authorization string, org uuid.UUID, pool string) string {
	t.Helper()
	return call(t, h, "POST", "/requests", authorization, `{"organization_id":"`+org.String()+`","pool_id":"`+pool+`","ip_family":4,"prefix_length":28,"justification":"x"}`, 201)["id"].(string)
}

// The constraint holds when two changes pass the handler's check together.
func TestCheckViolation_Live(t *testing.T) {
	db := newLiveDB(t)
	logs := captureLog(t)
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Post("/x/{case}", func(w http.ResponseWriter, r *http.Request) {
		pool := httpx.NameRequests(db.owner)
		var err error
		switch chi.URLParam(r, "case") {
		case "check":
			_, err = pool.Exec(r.Context(), `INSERT INTO lir_pools (id, name, slug, ip_family, min_prefix_length, max_prefix_length) VALUES (gen_random_uuid(), 'x', 'x', 4, 30, 25)`)
		case "input": // the message quotes the value
			_, err = pool.Exec(r.Context(), `SELECT $1::inet`, "secret-value")
		case "argument": // pgx quotes the value
			_, err = pool.Exec(r.Context(), `SELECT $1::int2`, 7654321)
		case "column": // and here
			var n int
			err = pool.QueryRow(r.Context(), `SELECT 'secret-value'::text AS c`).Scan(&n)
		}
		httpx.WriteMapped(w, err)
	})
	for name, want := range map[string]struct {
		code         int
		body, logged string
	}{
		"check":    {422, "a value is not allowed here", `"sqlstate":"23514"`},
		"input":    {500, "internal error", `"err":"database refused a value","sqlstate":"22P02"`},
		"argument": {500, "internal error", `"err":"cannot encode a query argument"`},
		"column":   {500, "internal error", `"err":"cannot read column c"`},
	} {
		logs.Reset()
		rec := send(r, "POST", "/x/"+name+"?q=secret-value", "", "")
		if rec.Code != want.code || strings.TrimSpace(rec.Body.String()) != `{"detail":"`+want.body+`"}` {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		got := logs.String()
		if !strings.Contains(got, want.logged) || !strings.Contains(got, `"route":"/x/{case}"`) || strings.Contains(got, "secret-value") || strings.Contains(got, "7654321") {
			t.Errorf("%s: logged %s", name, got)
		}
	}
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(jsonLog(&logs))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &logs
}

// Values the database cannot store are the caller's mistake, not a 500.
func TestUnstorableValues_Live(t *testing.T) {
	db := newLiveDB(t)
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	h := db.router()
	nic := bearer(t, db.user([]string{"lir:*:*"}, uuid.Nil))
	org := db.organization("Org")
	pool := newPool(t, h, nic, "p", db.network("10.20.0.0/24")...)
	asks := bearer(t, db.user([]string{"lir:requests:create"}, uuid.Nil)) // not the one who approves
	pending := newRequest(t, h, asks, org, pool)
	allocated := newRequest(t, h, asks, org, pool)
	alloc := call(t, h, "POST", "/requests/"+allocated+"/approve", nic, "", 200)["allocation"].(map[string]any)["id"].(string)

	body := func(base map[string]any, field, value string) string {
		m := map[string]any{field: value}
		for k, v := range base {
			if k != field {
				m[k] = v
			}
		}
		b, _ := json.Marshal(m)
		return string(b)
	}
	newPoolBody := map[string]any{"name": "q", "slug": "q", "ip_family": 4, "min_prefix_length": 25, "max_prefix_length": 30}
	requestBody := map[string]any{"organization_id": org, "ip_family": 4, "prefix_length": 28, "justification": "x"}
	for _, tc := range []struct {
		method, path string
		base         map[string]any
		field        string
		max          int // 0: no limit but the body size
	}{
		{"POST", "/pools", newPoolBody, "name", 128},
		{"POST", "/pools", newPoolBody, "slug", 64},
		{"POST", "/pools", newPoolBody, "description", 512},
		{"POST", "/pools", newPoolBody, "classification", 32},
		{"POST", "/pools", newPoolBody, "default_supernet_purpose", 32},
		{"POST", "/pools", newPoolBody, "arin_parent_net_handle", 64},
		{"PATCH", "/pools/" + pool, nil, "name", 128},
		{"PATCH", "/pools/" + pool, nil, "slug", 64},
		{"PATCH", "/pools/" + pool, nil, "description", 512},
		{"PATCH", "/pools/" + pool, nil, "classification", 32},
		{"PATCH", "/pools/" + pool, nil, "default_supernet_purpose", 32},
		{"PATCH", "/pools/" + pool, nil, "arin_parent_net_handle", 64},
		{"POST", "/requests", requestBody, "purpose", 32},
		{"POST", "/requests", requestBody, "classification", 32},
		{"POST", "/requests", requestBody, "justification", 0},
		{"POST", "/requests/" + pending + "/cancel", nil, "notes", 2048},
		{"POST", "/requests/" + pending + "/approve", nil, "notes", 2048},
		{"POST", "/requests/" + pending + "/reject", nil, "reason", 2048},
		{"POST", "/allocations/" + alloc + "/return-request", nil, "reason", 2048},
	} {
		if tc.max > 0 {
			refused(t, h, tc.method, tc.path, nic, body(tc.base, tc.field, strings.Repeat("a", tc.max+1)), 422, "a value is longer than allowed")
		}
		refused(t, h, tc.method, tc.path, nic, body(tc.base, tc.field, "a\x00b"), 422, "a value contains a character that cannot be stored")
	}
	refused(t, h, "GET", "/requests?status=%00", nic, "", 422, "a value contains a character that cannot be stored")
	refused(t, h, "GET", "/allocations?status=%ff", nic, "", 422, "a value contains a character that cannot be stored")

	// Nothing was saved, and the longest value fits, counted in characters.
	if got := call(t, h, "GET", "/requests/"+pending, nic, "", 200)["status"]; got != "pending_approval" {
		t.Errorf("request is %v", got)
	}
	if n := call(t, h, "GET", "/pools", nic, "", 200)["total"]; n != 1.0 {
		t.Errorf("%v pools, want 1", n)
	}
	call(t, h, "PATCH", "/pools/"+pool, nic, body(nil, "description", strings.Repeat("é", 512)), 200)
	call(t, h, "POST", "/requests/"+pending+"/cancel", nic, body(nil, "notes", strings.Repeat("a", 2048)), 200)
}

func TestConflicts_Live(t *testing.T) {
	db := newLiveDB(t)
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	h := db.router()
	nic := bearer(t, db.user([]string{"lir:*:*"}, uuid.Nil))
	newPool(t, h, nic, "p")
	refused(t, h, "POST", "/pools", nic, `{"name":"p","slug":"p","ip_family":4,"min_prefix_length":25,"max_prefix_length":30}`, 409, msgExists)
	refused(t, h, "POST", "/pools", nic, `{"name":"q","slug":"q","ip_family":4,"min_prefix_length":25,"max_prefix_length":30,"fabric_id":"`+uuid.NewString()+`"}`, 409, msgRelated)
	refused(t, h, "POST", "/requests", nic, `{"organization_id":"`+db.organization("Org").String()+`","pool_id":"`+uuid.NewString()+`","ip_family":4,"prefix_length":28,"justification":"x"}`, 409, msgRelated)
}

func TestPoolDelete_Live(t *testing.T) {
	db := newLiveDB(t)
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	h := db.router()
	nic := bearer(t, db.user([]string{"lir:*:*"}, uuid.Nil))
	reader := bearer(t, db.user([]string{"lir:pools:read", "lir:pools:update"}, uuid.Nil))
	org := db.organization("Org")
	nets := db.network("10.20.0.0/24", "10.21.0.0/24", "10.22.0.0/24", "10.23.0.0/24", "10.24.0.0/24", "10.25.0.0/24", "10.26.0.0/24")

	asks := bearer(t, db.user([]string{"lir:requests:create"}, uuid.Nil)) // not the one who approves
	pending := newPool(t, h, nic, "pending", nets[0])
	newRequest(t, h, nic, org, pending)
	cancelled := newPool(t, h, nic, "cancelled", nets[1])
	call(t, h, "POST", "/requests/"+newRequest(t, h, nic, org, cancelled)+"/cancel", nic, "", 200)
	allocated := newPool(t, h, nic, "allocated", nets[2])
	// Asked for one pool, approved into another: both stay referenced.
	elsewhere := newPool(t, h, nic, "elsewhere", nets[3])
	call(t, h, "POST", "/requests/"+newRequest(t, h, asks, org, elsewhere)+"/approve", nic, `{"approved_pool_id":"`+allocated+`"}`, 200)

	attached := func(pool string) int {
		return scan[int](db, `SELECT count(*) FROM supernets WHERE lir_pool_id = $1`, pool)
	}
	audited := func() int { return scan[int](db, `SELECT count(*) FROM audit_log WHERE action = 'lir.pool.delete'`) }
	for name, pool := range map[string]string{"pending": pending, "cancelled": cancelled, "allocated": allocated, "elsewhere": elsewhere} {
		refused(t, h, "DELETE", "/pools/"+pool, nic, "", 409, msgInUse)
		if n := attached(pool); n != 1 {
			t.Errorf("%s: %d sources after the refusal, want 1", name, n)
		}
	}

	// whileOpen deletes the pool while another session holds change open,
	// and commits that once the delete waits for it.
	whileOpen := func(pool string, code int, change string, args ...any) string {
		t.Helper()
		ctx := context.Background()
		tx, err := db.owner.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, change, args...); err != nil {
			t.Fatal(err)
		}
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- send(h, "DELETE", "/api/v1/lir/pools/"+pool, nic, "") }()
		db.eventually("the delete waits", func() bool {
			return scan[int](db, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) == 1
		})
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		rec := <-done
		if rec.Code != code {
			t.Errorf("%s: %d %s, want %d", change, rec.Code, rec.Body, code)
		}
		return strings.TrimSpace(rec.Body.String())
	}
	detachedBy := func(pool string) []uuid.UUID {
		t.Helper()
		var meta struct {
			Name, Slug string
			IDs        []uuid.UUID `json:"detached_supernet_ids"`
		}
		if err := json.Unmarshal([]byte(scan[string](db, `SELECT metadata_json::text FROM audit_log WHERE action = 'lir.pool.delete' AND target_id = $1`, pool)), &meta); err != nil {
			t.Fatal(err)
		}
		if meta.Name == "" || meta.Name != meta.Slug { // newPool gives both the same text
			t.Errorf("audit row names the pool %q, slug %q", meta.Name, meta.Slug)
		}
		return meta.IDs
	}

	// A request that arrives at the last moment still refuses the delete.
	raced := newPool(t, h, nic, "raced", nets[4])
	if got := whileOpen(raced, 409, `INSERT INTO lir_requests (id, organization_id, requester_user_id, pool_id, ip_family, prefix_length, justification)
		SELECT gen_random_uuid(), organization_id, requester_user_id, $1, 4, 28, 'x' FROM lir_requests LIMIT 1`, raced); got != `{"detail":"`+msgInUse+`"}` {
		t.Errorf("raced: %s", got)
	}
	if n := attached(raced); n != 1 {
		t.Errorf("raced: %d sources after the refusal, want 1", n)
	}
	gone := newPool(t, h, nic, "gone")
	if got := whileOpen(gone, 404, `DELETE FROM lir_pools WHERE id = $1`, gone); got != `{"detail":"lir pool not found"}` {
		t.Errorf("gone: %s", got)
	}

	free := newPool(t, h, nic, "free", nets[5], nets[6])
	call(t, h, "DELETE", "/pools/"+free, reader, "", 403)
	call(t, h, "DELETE", "/pools/"+free, "", "", 401)
	if n := audited(); n != 0 || attached(free) != 2 {
		t.Errorf("%d audit rows for refused deletes, %d sources left on the free pool", n, attached(free))
	}

	call(t, h, "DELETE", "/pools/"+free, nic, "", 204)
	refused(t, h, "DELETE", "/pools/"+free, nic, "", 404, "lir pool not found")
	if n := audited(); n != 1 {
		t.Fatalf("%d audit rows, want 1", n)
	}
	if ids := detachedBy(free); len(ids) != 2 || !slices.Contains(ids, nets[5]) || !slices.Contains(ids, nets[6]) {
		t.Errorf("detached_supernet_ids = %v", ids)
	}
	if n := scan[int](db, `SELECT count(*) FROM supernets WHERE id = ANY($1) AND lir_pool_id IS NULL`, nets[5:]); n != 2 {
		t.Errorf("%d free sources, want 2", n)
	}

	// A source attached at the last moment is in the row too.
	late := newPool(t, h, nic, "late", nets[5])
	whileOpen(late, 204, `UPDATE supernets SET lir_pool_id = $1 WHERE id = $2`, late, nets[6])
	if ids := detachedBy(late); len(ids) != 2 || !slices.Contains(ids, nets[5]) || !slices.Contains(ids, nets[6]) {
		t.Errorf("late: detached_supernet_ids = %v, want %v", ids, nets[5:])
	}

	// A pool without sources lists none.
	bare := newPool(t, h, nic, "bare")
	call(t, h, "DELETE", "/pools/"+bare, nic, "", 204)
	if got := scan[string](db, `SELECT metadata_json->>'detached_supernet_ids' FROM audit_log WHERE action = 'lir.pool.delete' AND target_id = $1`, bare); got != "[]" {
		t.Errorf("detached_supernet_ids = %s, want []", got)
	}
}

// The override in a chunked body decides which pool the block comes from.
func TestChunkedApprove_Live(t *testing.T) {
	db := newLiveDB(t)
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	h := db.router()
	srv := httptest.NewServer(h)
	defer srv.Close()
	nic := bearer(t, db.user([]string{"lir:*:*"}, uuid.Nil))
	asks := bearer(t, db.user([]string{"lir:requests:create"}, uuid.Nil)) // not the one who approves
	nets := db.network("10.20.0.0/24", "10.30.0.0/24")
	asked, override := newPool(t, h, nic, "asked", nets[0]), newPool(t, h, nic, "override", nets[1])
	request := newRequest(t, h, asks, db.organization("Org"), asked)

	body := struct{ io.Reader }{strings.NewReader(`{"approved_pool_id":"` + override + `","notes":"n"}`)}
	req, err := http.NewRequest("POST", srv.URL+"/api/v1/lir/requests/"+request+"/approve", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", nic)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Request    dbq.LirRequest    `json:"request"`
		Allocation dbq.LirAllocation `json:"allocation"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != 200 {
		t.Fatalf("%d, %v", resp.StatusCode, err)
	}
	if out.Allocation.Prefix != "10.30.0.0/28" || out.Allocation.PoolID.String() != override || out.Request.DecisionNotes == nil || *out.Request.DecisionNotes != "n" {
		t.Errorf("allocation %s from pool %s, notes %v", out.Allocation.Prefix, out.Allocation.PoolID, out.Request.DecisionNotes)
	}
}

// Rows with equal sort values appear exactly once over all pages, and a
// limited caller's pages hold only their own.
func TestPaging_Live(t *testing.T) {
	db := newLiveDB(t)
	cleanEnv(t)
	t.Setenv("DCIM_JWT_SECRET", testSecret)
	h := db.router()
	orgA, orgB := db.organization("Org A"), db.organization("Org B")
	user := db.user([]string{"lir:*:*"}, uuid.Nil)
	nic := bearer(t, user)
	tenant := bearer(t, db.user([]string{"lir:requests:read", "lir:allocations:read"}, orgA))
	const perOrg = 13
	source := db.network("10.20.0.0/16")[0]
	pool := newPool(t, h, nic, "p")
	// The same prefix in several VRFs gives sources an equal sort value.
	db.exec(`INSERT INTO vrfs (id, fabric_id, name, is_default)
		SELECT gen_random_uuid(), fabric_id, 'v' || n, FALSE FROM supernets, generate_series(1, $2::int) n WHERE id = $1`, source, 2*perOrg)
	db.exec(`INSERT INTO supernets (id, fabric_id, vrf_id, prefix, lir_pool_id)
		SELECT gen_random_uuid(), fabric_id, id, '10.40.0.0/24', $1 FROM vrfs WHERE name LIKE 'v%'`, pool)
	for _, org := range []uuid.UUID{orgA, orgB} {
		db.exec(`INSERT INTO lir_requests (id, organization_id, requester_user_id, ip_family, prefix_length, justification, submitted_at)
			SELECT gen_random_uuid(), $1, $2, 4, 28, 'x', '2026-01-01' FROM generate_series(1, $3::int)`, org, user, perOrg)
	}
	db.exec(`INSERT INTO lir_allocations (id, request_id, organization_id, pool_id, pool_supernet_id, tenant_supernet_id, prefix, allocated_by_user_id, allocated_at)
		SELECT gen_random_uuid(), r.id, r.organization_id, $1, $2, s.id, '10.40.0.0/28', $3, '2026-01-01'
		FROM (SELECT id, organization_id, row_number() OVER () n FROM lir_requests) r
		JOIN (SELECT id, row_number() OVER () n FROM supernets WHERE lir_pool_id = $1) s USING (n)`, pool, source, user)

	for _, tc := range []struct {
		name, path, authorization string
		total                     int
	}{
		{"requests", "/requests", nic, 2 * perOrg},
		{"allocations", "/allocations", nic, 2 * perOrg},
		{"pool sources", "/pools/" + pool + "/supernets", nic, 2 * perOrg},
		{"requests, one organization", "/requests", tenant, perOrg},
		{"allocations, one organization", "/allocations", tenant, perOrg},
	} {
		var ids []string
		page := func(offset int) []any {
			out := call(t, h, "GET", fmt.Sprintf("%s?limit=5&offset=%d", tc.path, offset), tc.authorization, "", 200)
			if out["total"] != float64(tc.total) {
				t.Errorf("%s, offset %d: total %v, want %d", tc.name, offset, out["total"], tc.total)
			}
			return out["items"].([]any)
		}
		for offset := 0; offset < tc.total; offset += 5 {
			for _, item := range page(offset) {
				row := item.(map[string]any)
				ids = append(ids, row["id"].(string))
				if org, ok := row["organization_id"]; ok && tc.authorization == tenant && org != orgA.String() {
					t.Errorf("%s: row of organization %v", tc.name, org)
				}
			}
		}
		// Rows with equal times or prefixes are ordered by id, descending for times.
		want := slices.Sorted(slices.Values(ids))
		if !strings.HasPrefix(tc.name, "pool") {
			slices.Reverse(want)
		}
		if !slices.Equal(ids, want) {
			t.Errorf("%s: not ordered by id: %v", tc.name, ids)
		}
		if n := len(slices.Compact(want)); n != tc.total || len(ids) != tc.total {
			t.Errorf("%s: %d rows, %d different, over all pages, want %d", tc.name, len(ids), n, tc.total)
		}
		if past := page(2 * perOrg); len(past) != 0 {
			t.Errorf("%s: %d rows past the end", tc.name, len(past))
		}
	}
}
