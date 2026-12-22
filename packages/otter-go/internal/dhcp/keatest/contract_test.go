package keatest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/dhcp/diff"
	"github.com/usg-dcim/packages/otter-go/internal/dhcp/kea"
	"github.com/usg-dcim/packages/otter-go/internal/dhcp/keatest"
	"github.com/usg-dcim/packages/otter-go/internal/dhcp/push"
)

// store is a one-scope database for push and diff.
type store struct {
	scope      dbq.GetDhcpScopeForPushRow
	server     dbq.GetDhcpServerForPushRow
	history    []dbq.InsertDhcpScopePushHistoryParams
	lastPush   dbq.UpdateDhcpServerLastPushParams
	diffStatus string
}

func (s *store) GetDhcpScopeForPush(context.Context, uuid.UUID) (dbq.GetDhcpScopeForPushRow, error) {
	return s.scope, nil
}
func (s *store) GetDhcpServerForPush(context.Context, uuid.UUID) (dbq.GetDhcpServerForPushRow, error) {
	return s.server, nil
}
func (s *store) GetDhcpScopeTemplateForPush(context.Context, uuid.UUID) (dbq.DhcpScopeTemplate, error) {
	return dbq.DhcpScopeTemplate{}, pgx.ErrNoRows
}
func (s *store) ListKeaSubnetIDsForServer(context.Context, uuid.UUID) ([]int32, error) {
	return nil, nil
}
func (s *store) UpdateDhcpScopeKeaSubnetID(_ context.Context, a dbq.UpdateDhcpScopeKeaSubnetIDParams) error {
	s.scope.KeaSubnetID = a.KeaSubnetID
	return nil
}
func (s *store) UpdateDhcpScopeAfterSuccessfulPush(context.Context, uuid.UUID) error { return nil }
func (s *store) UpdateDhcpServerLastPush(_ context.Context, a dbq.UpdateDhcpServerLastPushParams) error {
	s.lastPush = a
	return nil
}
func (s *store) InsertDhcpScopePushHistory(_ context.Context, a dbq.InsertDhcpScopePushHistoryParams) error {
	s.history = append(s.history, a)
	return nil
}
func (s *store) WriteDhcpScopeDiffState(_ context.Context, a dbq.WriteDhcpScopeDiffStateParams) error {
	s.diffStatus = *a.LastDiffStatus
	return nil
}

// env is one scope on one Kea server, real or fake.
type env struct {
	t   *testing.T
	db  *store
	kea *kea.Client
	srv *keatest.Server // nil on a real Kea
}

func (e *env) push() push.Result {
	e.t.Helper()
	r, err := push.PushScope(context.Background(), e.db,
		func(dbq.GetDhcpServerForPushRow) push.KeaClient { return e.kea }, e.db.scope.ID)
	if err != nil {
		e.t.Fatalf("PushScope: %v", err)
	}
	return r
}

func (e *env) mustPush() push.Result {
	e.t.Helper()
	r := e.push()
	if r.Status != kea.StatusOK {
		e.t.Fatalf("push: status=%q error=%q, want ok", r.Status, r.Error)
	}
	return r
}

func (e *env) diff() diff.Result {
	e.t.Helper()
	r, err := diff.DiffScope(context.Background(), e.db,
		func(dbq.GetDhcpServerForPushRow) diff.KeaClient { return e.kea }, e.db.scope.ID)
	if err != nil {
		e.t.Fatalf("DiffScope: %v", err)
	}
	return r
}

func (e *env) wantDiff(want diff.Status, fields ...string) {
	e.t.Helper()
	r := e.diff()
	got := []string{}
	for k := range r.Delta {
		got = append(got, k)
	}
	slices.Sort(got)
	if r.Status != want || !slices.Equal(got, append([]string{}, fields...)) {
		b, _ := json.Marshal(r.Delta)
		e.t.Fatalf("diff: status=%q fields=%v error=%q, want %q %v\ndelta: %s", r.Status, got, r.Error, want, fields, b)
	}
}

func (e *env) removeFromKea() {
	e.t.Helper()
	del := e.kea.Subnet4Del
	if e.db.scope.IPFamily == 6 {
		del = e.kea.Subnet6Del
	}
	if _, err := del(context.Background(), int64(*e.db.scope.KeaSubnetID)); err != nil {
		e.t.Fatal(err)
	}
}

// forEachKea runs fn against the fake, and against a real server when
// KEA_TEST_URL4 / KEA_TEST_URL6 name one, with KEA_TEST_USER and
// KEA_TEST_PASSWORD if it wants a login. The real server must be
// disposable, have the subnet_cmds and host_cmds hooks loaded and have no
// subnets.
func forEachKea(t *testing.T, scope dbq.GetDhcpScopeForPushRow, fn func(*testing.T, *env)) {
	forEachKeaLike(t, &keatest.Server{}, "KEA_TEST_URL", scope, fn)
}

func forEachKeaLike(t *testing.T, fake *keatest.Server, envVar string, scope dbq.GetDhcpScopeForPushRow, fn func(*testing.T, *env)) {
	run := func(name, url string, fake *keatest.Server) {
		t.Run(name, func(t *testing.T) {
			s := scope
			s.ID, s.DhcpServerID, s.Enabled = uuid.New(), uuid.New(), true
			e := &env{t: t, srv: fake, kea: kea.New(url, os.Getenv("KEA_TEST_USER"), os.Getenv("KEA_TEST_PASSWORD")), db: &store{
				scope:  s,
				server: dbq.GetDhcpServerForPushRow{ID: s.DhcpServerID, KeaURL: url, Enabled: true},
			}}
			t.Cleanup(func() {
				if e.db.scope.KeaSubnetID != nil {
					e.removeFromKea()
				}
			})
			fn(t, e)
		})
	}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	run("fake", srv.URL, fake)

	if realURL := os.Getenv(fmt.Sprintf("%s%d", envVar, scope.IPFamily)); realURL != "" {
		run("real", realURL, nil)
	}
}

func scopeV4() dbq.GetDhcpScopeForPushRow {
	return dbq.GetDhcpScopeForPushRow{
		IPFamily: 4, Prefix: "10.0.0.0/24",
		PoolsJSON: json.RawMessage(`[
			{"first":"10.0.0.128","last":"10.0.0.255"},
			{"first":"10.0.0.10","last":"10.0.0.99"},
			{"first":"10.0.0.5","last":"10.0.0.5"}]`),
		OptionsJSON: json.RawMessage(`[
			{"code":3,"name":"routers","data":"10.0.0.1"},
			{"name":"domain-name-servers","data":"10.0.0.2, 10.0.0.3"},
			{"code":224,"data":"0a:0b"}]`),
	}
}

func scopeV6() dbq.GetDhcpScopeForPushRow {
	return dbq.GetDhcpScopeForPushRow{
		IPFamily: 6, Prefix: "2001:db8::/48",
		PoolsJSON: json.RawMessage(`[
			{"first":"2001:DB8::10","last":"2001:db8::ffff"},
			{"first":"2001:db8:0:1::","last":"2001:db8:0:1:ffff:ffff:ffff:ffff"}]`),
		PdPoolsJSON: json.RawMessage(`[{"prefix":"2001:DB8:0:8000::/52","delegated_len":56}]`),
		OptionsJSON: json.RawMessage(`[{"code":23,"data":"2001:DB8::1"}]`),
	}
}

func bothFamilies(t *testing.T, fn func(*testing.T, *env)) {
	t.Run("v4", func(t *testing.T) { forEachKea(t, scopeV4(), fn) })
	t.Run("v6", func(t *testing.T) { forEachKea(t, scopeV6(), fn) })
}

func TestPushThenDiff_InSync(t *testing.T) {
	bothFamilies(t, func(_ *testing.T, e *env) {
		e.mustPush()
		e.wantDiff(diff.StatusInSync)
		e.mustPush() // now an update
		e.wantDiff(diff.StatusInSync)
	})
}

func TestDiff_RealChangesAreStillReported(t *testing.T) {
	bothFamilies(t, func(_ *testing.T, e *env) {
		e.mustPush()
		pools, options := e.db.scope.PoolsJSON, e.db.scope.OptionsJSON

		var list []map[string]any
		_ = json.Unmarshal(pools, &list)
		e.db.scope.PoolsJSON, _ = json.Marshal(list[:len(list)-1])
		e.wantDiff(diff.StatusDrifted, "pools")
		e.db.scope.PoolsJSON = pools

		_ = json.Unmarshal(options, &list)
		list[0]["data"] = map[int32]string{4: "10.0.0.9", 6: "2001:db8::9"}[e.db.scope.IPFamily]
		e.db.scope.OptionsJSON, _ = json.Marshal(list)
		e.wantDiff(diff.StatusDrifted, "option-data")
		e.db.scope.OptionsJSON = options

		if e.db.scope.IPFamily == 6 {
			e.db.scope.PdPoolsJSON = json.RawMessage(`[{"prefix":"2001:db8:0:8000::/52","delegated_len":60}]`)
			e.wantDiff(diff.StatusDrifted, "pd-pools")
		}
		e.mustPush()
		e.wantDiff(diff.StatusInSync)
	})
}

func TestPush_SubnetMissingFromKea_IsAddedBackWithSameID(t *testing.T) {
	bothFamilies(t, func(t *testing.T, e *env) {
		id := *e.mustPush().KeaSubnetID
		e.removeFromKea()
		e.wantDiff(diff.StatusMissingFromKea)

		r := e.mustPush()
		if r.KeaSubnetID == nil || *r.KeaSubnetID != id {
			t.Errorf("kea_subnet_id = %v, want %d", r.KeaSubnetID, id)
		}
		if op := e.db.history[len(e.db.history)-1].Operation; op != "add" {
			t.Errorf("history operation = %q, want add", op)
		}
		e.wantDiff(diff.StatusInSync)
	})
}
