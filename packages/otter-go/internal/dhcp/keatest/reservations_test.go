package keatest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/usg-dcim/packages/otter-go/internal/dhcp/diff"
	"github.com/usg-dcim/packages/otter-go/internal/dhcp/kea"
	"github.com/usg-dcim/packages/otter-go/internal/dhcp/keatest"
)

// res is one reservation: n picks the identifier, ip the address.
type res struct {
	n, ip    int
	hostname string
}

func (e *env) reserve(list ...res) {
	out := []map[string]any{}
	for _, r := range list {
		m := map[string]any{"mac": fmt.Sprintf("00:11:22:33:44:%02x", r.n), "ip": fmt.Sprintf("10.0.0.%d", r.ip)}
		if e.db.scope.IPFamily == 6 {
			m = map[string]any{"duid": fmt.Sprintf("00:03:00:01:AA:%02x", r.n), "ip": fmt.Sprintf("2001:DB8::%d", r.ip)}
		}
		if r.hostname != "" {
			m["hostname"] = r.hostname
		}
		out = append(out, m)
	}
	e.db.scope.ReservationsJSON, _ = json.Marshal(out)
}

// addToKea adds a reservation behind DCIM's back.
func (e *env) addToKea(h map[string]any) {
	e.t.Helper()
	h["subnet-id"] = *e.db.scope.KeaSubnetID
	resp, err := e.kea.ReservationAdd(context.Background(), e.db.scope.IPFamily, h)
	if err != nil {
		e.t.Fatal(err)
	}
	if status, msg := kea.InterpretResponse(resp); status != kea.StatusOK {
		e.t.Fatal(msg)
	}
}

func (e *env) wantPushProblem(status kea.Status, parts ...string) {
	e.t.Helper()
	r := e.push()
	if r.Status != status {
		e.t.Errorf("status = %q (%s), want %q", r.Status, r.Error, status)
	}
	h, last := e.db.history[len(e.db.history)-1], e.db.lastPush
	if h.Error == nil || last.LastPushError == nil {
		e.t.Fatalf("problem not recorded: result %q, history %v, server %v", r.Error, h.Error, last.LastPushError)
	}
	for _, p := range parts {
		for where, text := range map[string]string{"result": r.Error, "history": *h.Error, "server": *last.LastPushError} {
			if !strings.Contains(text, p) {
				e.t.Errorf("%s error = %q, want it to contain %q", where, text, p)
			}
		}
	}
	if r.KeaSubnetID == nil || e.db.scope.KeaSubnetID == nil {
		e.t.Error("kea_subnet_id was cleared although Kea has the subnet")
	}
}

func TestReservations_FollowTheScope(t *testing.T) {
	bothFamilies(t, func(t *testing.T, e *env) {
		steps := []struct {
			name string
			list []res
		}{
			{"first push", []res{{1, 20, "Host-A"}, {2, 21, ""}}},
			{"one added", []res{{1, 20, "Host-A"}, {2, 21, ""}, {3, 22, ""}}},
			{"address changed", []res{{1, 20, "Host-A"}, {2, 21, ""}, {3, 23, ""}}},
			{"addresses swapped", []res{{1, 21, "Host-A"}, {2, 20, ""}, {3, 23, ""}}},
			{"hostname changed", []res{{1, 21, "host-b"}, {2, 20, ""}, {3, 23, ""}}},
			{"hostname removed", []res{{1, 21, ""}, {2, 20, ""}, {3, 23, ""}}},
			{"one removed", []res{{1, 21, ""}, {2, 20, ""}}},
			{"address given to another host", []res{{4, 21, ""}, {2, 20, ""}}},
			{"all removed", nil},
		}
		for i, s := range steps {
			e.reserve(s.list...)
			if i > 0 {
				e.wantDiff(diff.StatusDrifted, "reservations")
			}
			if r := e.mustPush(); r.Error != "" {
				t.Errorf("%s: unexpected warning %q", s.name, r.Error)
			}
			r := e.diff()
			if r.Status != diff.StatusInSync {
				t.Fatalf("%s: diff after push = %q, delta %v, error %q", s.name, r.Status, r.Delta, r.Error)
			}
			if got := r.KeaSubnet["reservations"].([]map[string]any); len(got) != len(s.list) {
				t.Fatalf("%s: Kea has %d reservations, want %d", s.name, len(got), len(s.list))
			}
		}
	})
}

func TestReservations_UnchangedOnesAreLeftAlone(t *testing.T) {
	forEachKea(t, scopeV4(), func(t *testing.T, e *env) {
		e.reserve(res{1, 20, ""}, res{2, 21, ""})
		e.mustPush()
		if e.srv == nil {
			return // needs the fake's command log
		}
		before := len(e.srv.Commands())
		e.mustPush()
		got := strings.Join(e.srv.Commands()[before:], " ")
		if want := "subnet4-update reservation-get-all config-write"; got != want {
			t.Errorf("commands = %q, want %q", got, want)
		}
		e.reserve(res{1, 22, ""}, res{2, 21, ""})
		before = len(e.srv.Commands())
		e.mustPush()
		got = strings.Join(e.srv.Commands()[before:], " ")
		if want := "subnet4-update reservation-get-all reservation-del reservation-add config-write"; got != want {
			t.Errorf("commands = %q, want %q", got, want)
		}
	})
}

func TestReservations_SentAgainWhenSubnetIsAddedBack(t *testing.T) {
	bothFamilies(t, func(t *testing.T, e *env) {
		e.reserve(res{1, 20, ""}, res{2, 21, ""})
		e.mustPush()
		e.removeFromKea()
		e.mustPush()
		if op := e.db.history[1].Operation; op != "add" {
			t.Errorf("operation = %q, want add", op)
		}
		e.wantDiff(diff.StatusInSync)
	})
}

// DCIM owns the whole scope: a reservation made elsewhere shows as drift
// first, and the next push removes it.
func TestReservations_ForeignOnesShowInDiffThenAreRemoved(t *testing.T) {
	bothFamilies(t, func(_ *testing.T, e *env) {
		e.mustPush()
		if e.db.scope.IPFamily == 4 {
			e.addToKea(map[string]any{"client-id": "01:aa:bb", "ip-address": "10.0.0.30"})
			e.addToKea(map[string]any{"hw-address": "00:11:22:33:44:99", "ip-address": "10.0.0.31"})
		} else {
			e.addToKea(map[string]any{"hw-address": "00:11:22:33:44:99", "ip-addresses": []any{"2001:db8::31"}})
		}
		e.wantDiff(diff.StatusDrifted, "reservations")
		e.mustPush()
		e.wantDiff(diff.StatusInSync)
	})
}

func TestReservations_PartialFailureIsNotSuccess(t *testing.T) {
	bothFamilies(t, func(_ *testing.T, e *env) {
		e.reserve(res{1, 20, ""}, res{2, 21, ""})
		// Outside the subnet, so Kea refuses it.
		s := strings.NewReplacer("10.0.0.21", "10.9.0.21", "2001:DB8::21", "2001:DB9::21")
		e.db.scope.ReservationsJSON = json.RawMessage(s.Replace(string(e.db.scope.ReservationsJSON)))
		e.wantPushProblem(kea.StatusError, "1 of 2 reservation change(s)", ":02", "not matching")
		if e.srv != nil {
			if c := e.srv.Commands(); c[len(c)-1] != "config-write" {
				e.t.Errorf("last command = %q, want config-write", c[len(c)-1])
			}
		}
		e.wantDiff(diff.StatusDrifted, "reservations")

		e.reserve(res{1, 20, ""}, res{2, 21, ""})
		e.mustPush()
		e.wantDiff(diff.StatusInSync)
	})
}

func TestReservations_DuplicateIdentifierIsReported(t *testing.T) {
	bothFamilies(t, func(_ *testing.T, e *env) {
		e.reserve(res{1, 20, ""}, res{1, 21, ""})
		for range 2 { // and stays reported on the next push
			e.wantPushProblem(kea.StatusError, "already been added")
			e.wantDiff(diff.StatusDrifted, "reservations")
		}
	})
}

func TestReservations_WithoutAddressAreReported(t *testing.T) {
	forEachKea(t, scopeV4(), func(_ *testing.T, e *env) {
		e.db.scope.ReservationsJSON = json.RawMessage(`[{"mac":"00:11:22:33:44:01"}]`)
		e.wantPushProblem(kea.StatusError, "1 reservation(s) not sent")
		e.wantDiff(diff.StatusError)
	})
}

func TestReservations_OtherNotations(t *testing.T) {
	forEachKea(t, scopeV4(), func(_ *testing.T, e *env) {
		e.db.scope.ReservationsJSON = json.RawMessage(`[
			{"mac":"00-11-22-33-44-AA","ip":"10.0.0.20"}, {"mac":"0011.2233.44bb","ip":"10.0.0.21"}]`)
		e.mustPush()
		e.wantDiff(diff.StatusInSync)
	})
}

// KEA_TEST_NOHOST_URL4/6 name real servers with subnet_cmds only.
func TestReservations_HookNotLoaded(t *testing.T) {
	check := func(_ *testing.T, e *env) {
		// Nothing to lose: accepted, with a warning.
		e.wantPushProblem(kea.StatusOK, "host_cmds")
		if r := e.diff(); r.Status != diff.StatusError || !strings.Contains(r.Error, "host_cmds") {
			e.t.Errorf("diff = %q %q, want error naming host_cmds", r.Status, r.Error)
		}
		e.reserve(res{1, 20, ""})
		e.wantPushProblem(kea.StatusUnsupported, "none of its 1 reservation(s)", "host_cmds")
		// A difference that can be read is still reported as drift.
		e.db.scope.PoolsJSON = json.RawMessage(`[]`)
		e.wantDiff(diff.StatusDrifted, "pools")
	}
	t.Run("v4", func(t *testing.T) {
		forEachKeaLike(t, &keatest.Server{NoHostCmds: true}, "KEA_TEST_NOHOST_URL", scopeV4(), check)
	})
	t.Run("v6", func(t *testing.T) {
		forEachKeaLike(t, &keatest.Server{NoHostCmds: true}, "KEA_TEST_NOHOST_URL", scopeV6(), check)
	})
}

func TestPush_ConfigWriteFailureIsReported(t *testing.T) {
	forEachKeaLike(t, &keatest.Server{FailConfigWrite: true}, "KEA_TEST_READONLY_URL", scopeV4(), func(_ *testing.T, e *env) {
		e.wantPushProblem(kea.StatusError, "config_write failed", "restart")
	})
}
