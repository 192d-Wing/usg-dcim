// Package diff is the Go port of Python's diff_scope orchestrator
// at services/dhcp_push.py:837-931. Compares what DCIM would render
// against what Kea currently has on disk, returning one of five
// terminal states:
//
//   - never_pushed     — scope has no kea_subnet_id; nothing to diff
//   - missing_from_kea — DCIM has an id but Kea returns result=3
//   - in_sync          — DCIM == Kea on every authored field
//   - drifted          — delta dict says what changed
//   - error            — transport failure or unexpected Kea response,
//     or everything that could be read matches but the reservations could
//     not be read (host_cmds hook not loaded)
//
// `missing_from_kea` is the cue to call push.PushScope; `drifted`
// surfaces a per-key delta the operator decides what to do with.
//
// Pure helpers (DiffSubnetObjects, ExtractKeaSubnet) are
// exported because the bulk-diff endpoint in a follow-up PR runs them
// against pre-loaded scope+server sets without re-orchestrating the
// load. PersistDiffState writes back via the Querier, mirroring
// services/dhcp_push.py:934 persist_diff_state.
package diff

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/dhcp/bundle"
	"github.com/usg-dcim/packages/otter-go/internal/dhcp/hosts"
	"github.com/usg-dcim/packages/otter-go/internal/dhcp/kea"
)

// Status enumerates the five terminal states. Strings are byte-
// identical to Python's so audit log rows + UI labels travel
// through the migration unchanged.
type Status string

const (
	StatusNeverPushed    Status = "never_pushed"
	StatusMissingFromKea Status = "missing_from_kea"
	StatusInSync         Status = "in_sync"
	StatusDrifted        Status = "drifted"
	StatusError          Status = "error"
)

// unexpectedShapeFmt is the prefix the diff orchestrator emits when
// Kea's response shape isn't parseable. Truncated to 1024 bytes
// downstream so log readers see a useful tail instead of an arbitrary
// dump. Centralized so sonar's S1192 duplicate-literal check doesn't
// flag the three call sites that share it.
const unexpectedShapeFmt = "unexpected Kea response: %s"

// listFields are the keys compared item by item, in any order; see
// sameItems.
var listFields = map[string]bool{
	"pools":       true,
	"pd-pools":    true,
	"option-data": true,
}

// Querier is the slim DB surface diff needs. *dbq.Queries
// satisfies it. The HTTP handler in a follow-up PR composes this
// with the larger ipam.Querier via embedding.
type Querier interface {
	GetDhcpScopeForPush(ctx context.Context, id uuid.UUID) (dbq.GetDhcpScopeForPushRow, error)
	GetDhcpServerForPush(ctx context.Context, id uuid.UUID) (dbq.GetDhcpServerForPushRow, error)
	GetDhcpScopeTemplateForPush(ctx context.Context, id uuid.UUID) (dbq.DhcpScopeTemplate, error)
	WriteDhcpScopeDiffState(ctx context.Context, arg dbq.WriteDhcpScopeDiffStateParams) error
}

// KeaClient is the slim view of *kea.Client diff uses — just the
// read commands. Defined here (not imported from push) so
// the diff package has no compile-time dependency on push.
type KeaClient interface {
	Subnet4Get(ctx context.Context, subnetID int64) ([]byte, error)
	Subnet6Get(ctx context.Context, subnetID int64) ([]byte, error)
	ReservationGetAll(ctx context.Context, ipFamily int32, subnetID int64) ([]byte, error)
}

// KeaClientBuilder mirrors push.KeaClientBuilder. Production wires
// kea.New(...); tests inject a fake.
type KeaClientBuilder func(server dbq.GetDhcpServerForPushRow) KeaClient

// DefaultKeaClientBuilder wires production *kea.Client instances.
// Same shape as push.DefaultKeaClientBuilder; not shared because
// the KeaClient interface here is a strict subset.
func DefaultKeaClientBuilder(server dbq.GetDhcpServerForPushRow) KeaClient {
	user, pass := "", ""
	if server.AuthUsername != nil {
		user = *server.AuthUsername
	}
	if server.AuthPassword != nil {
		pass = *server.AuthPassword
	}
	return kea.New(server.KeaURL, user, pass)
}

// Result is the per-call return shape. Mirrors Python's DiffResult
// dataclass (services/dhcp_push.py:756). DCIMSubnet is populated
// for every status except NeverPushed (we render before calling
// Kea even on the error paths so the operator can see what DCIM
// would have shipped). KeaSubnet is populated only when Kea
// returned a parseable subnet object.
type Result struct {
	ScopeID     uuid.UUID
	KeaSubnetID *int32
	Status      Status
	DCIMSubnet  map[string]any
	KeaSubnet   map[string]any
	Delta       map[string]any // field-name → {"dcim": v, "kea": v}
	Error       string
}

// DiffScope is the orchestrator entry point. Loads the scope +
// server + (optional) template, renders the DCIM-side subnet,
// pulls the Kea-side subnet via Subnet{4,6}Get, computes the delta.
// Returns Result with one of five Status values; non-nil error is
// returned only for unexpected internal failures (DB unreachable,
// template fetch errored). Pre-call refusals and Kea transport
// failures surface as Result.Status="error".
func DiffScope(ctx context.Context, q Querier, build KeaClientBuilder, scopeID uuid.UUID) (Result, error) {
	scope, err := q.GetDhcpScopeForPush(ctx, scopeID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Result{ScopeID: scopeID, Status: StatusError, Error: "scope not found"}, nil
		}
		return Result{}, fmt.Errorf("load scope: %w", err)
	}
	// Never-pushed short-circuit — no Kea state to compare against.
	if scope.KeaSubnetID == nil {
		return Result{ScopeID: scope.ID, Status: StatusNeverPushed}, nil
	}
	server, err := q.GetDhcpServerForPush(ctx, scope.DhcpServerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Result{ScopeID: scopeID, KeaSubnetID: scope.KeaSubnetID,
				Status: StatusError, Error: "parent dhcp server not found"}, nil
		}
		return Result{}, fmt.Errorf("load server: %w", err)
	}
	tpl, err := loadTemplate(ctx, q, scope.TemplateID)
	if err != nil {
		return Result{}, fmt.Errorf("load template: %w", err)
	}
	dcimSubnet := renderDCIMSubnet(scope, tpl)
	client := build(server)
	rawResp, rpcErr := fetchKeaSubnet(ctx, client, scope.IPFamily, int64(*scope.KeaSubnetID))
	if rpcErr != nil {
		return Result{
			ScopeID: scope.ID, KeaSubnetID: scope.KeaSubnetID,
			Status: StatusError, DCIMSubnet: dcimSubnet,
			Error: fmt.Sprintf("transport_error: %s", rpcErr.Error()),
		}, nil
	}
	keaSubnet, parseStatus, parseErr := ExtractKeaSubnet(rawResp, scope.IPFamily)
	if keaSubnet == nil {
		return Result{
			ScopeID: scope.ID, KeaSubnetID: scope.KeaSubnetID,
			Status: parseStatus, DCIMSubnet: dcimSubnet, Error: parseErr,
		}, nil
	}
	// subnetN-get never includes reservations, so fetch them separately
	// and show them where DCIM renders its own.
	unchecked := ""
	if reservations, err := fetchReservations(ctx, client, scope.IPFamily, int64(*scope.KeaSubnetID)); err != nil {
		unchecked = fmt.Sprintf("reservations not compared: %s", err)
	} else {
		keaSubnet["reservations"] = reservations
	}
	delta := DiffSubnetObjects(dcimSubnet, keaSubnet)
	if unchecked != "" {
		delete(delta, "reservations") // unknown, which is not the same as different
	} else if rendered, _ := dcimSubnet["reservations"].([]map[string]any); hosts.Skipped(scope.ReservationsJSON, len(rendered)) > 0 {
		unchecked = "some reservations in DCIM have no address or identifier, so Kea cannot have them"
	}
	status := StatusInSync
	switch {
	case len(delta) > 0:
		status = StatusDrifted
	case unchecked != "":
		status = StatusError
	}
	return Result{
		ScopeID: scope.ID, KeaSubnetID: scope.KeaSubnetID,
		Status: status, DCIMSubnet: dcimSubnet, KeaSubnet: keaSubnet, Delta: delta,
		Error: unchecked,
	}, nil
}

func renderDCIMSubnet(scope dbq.GetDhcpScopeForPushRow, tpl *dbq.DhcpScopeTemplate) map[string]any {
	bundleScope := bundle.FromDbqScopeForPush(scope)
	var bundleTpl *bundle.Template
	if tpl != nil {
		t := bundle.FromDbqTemplate(*tpl)
		bundleTpl = &t
	}
	effective := bundle.MergeTemplateIntoScope(bundleScope, bundleTpl)
	keaID := int64(*scope.KeaSubnetID)
	if scope.IPFamily == 4 {
		return bundle.RenderKeaSubnet4(effective, keaID)
	}
	return bundle.RenderKeaSubnet6(effective, keaID)
}

func fetchKeaSubnet(ctx context.Context, client KeaClient, ipFamily int32, subnetID int64) ([]byte, error) {
	if ipFamily == 4 {
		return client.Subnet4Get(ctx, subnetID)
	}
	return client.Subnet6Get(ctx, subnetID)
}

func fetchReservations(ctx context.Context, client KeaClient, ipFamily int32, subnetID int64) ([]map[string]any, error) {
	resp, err := client.ReservationGetAll(ctx, ipFamily, subnetID)
	if err != nil {
		return nil, fmt.Errorf("transport_error: %w", err)
	}
	return hosts.Parse(resp)
}

func loadTemplate(ctx context.Context, q Querier, templateID *uuid.UUID) (*dbq.DhcpScopeTemplate, error) {
	if templateID == nil {
		return nil, nil
	}
	tpl, err := q.GetDhcpScopeTemplateForPush(ctx, *templateID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &tpl, nil
}

// ExtractKeaSubnet plucks the subnet object out of Kea's
// subnet{4,6}-get response. Returns (nil, status, error) when the
// shape isn't a parseable subnet:
//   - status=missing_from_kea when result=3 (the operator-visible
//     "Kea forgot about us" case)
//   - status=error for malformed responses (truncates the offender
//     for log readability)
//
// Mirrors services/dhcp_push.py:815 _extract_kea_subnet exactly.
func ExtractKeaSubnet(raw []byte, ipFamily int32) (map[string]any, Status, string) {
	var entries []map[string]any
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, StatusError, fmt.Sprintf("unexpected Kea response shape: %s", truncate(raw, 1024))
	}
	if len(entries) == 0 {
		return nil, StatusError, "unexpected Kea response: empty list"
	}
	first := entries[0]
	if code, ok := numericResultCode(first["result"]); ok && code == 3 {
		return nil, StatusMissingFromKea, ""
	}
	args, ok := first["arguments"].(map[string]any)
	if !ok {
		return nil, StatusError, fmt.Sprintf(unexpectedShapeFmt, truncate(raw, 1024))
	}
	listKey := "subnet4"
	if ipFamily == 6 {
		listKey = "subnet6"
	}
	subnets, ok := args[listKey].([]any)
	if !ok || len(subnets) == 0 {
		return nil, StatusError, fmt.Sprintf(unexpectedShapeFmt, truncate(raw, 1024))
	}
	subnet, ok := subnets[0].(map[string]any)
	if !ok {
		return nil, StatusError, fmt.Sprintf(unexpectedShapeFmt, truncate(raw, 1024))
	}
	return subnet, "", ""
}

// DiffSubnetObjects returns the per-key delta between DCIM's
// rendered subnet and Kea's reported subnet. Only keys DCIM
// authored appear in the delta — Kea-added fields (timestamps,
// internal counters, defaulted options) are ignored. A key
// present in DCIM but missing in Kea is reported as
// {"dcim": X, "kea": nil}. Empty return = no drift.
//
// Kea never returns reservations from subnetN-get; DiffScope adds them to
// kea before calling this.
func DiffSubnetObjects(dcim, kea map[string]any) map[string]any {
	delta := map[string]any{}
	for key, dcimVal := range dcim {
		keaVal := kea[key]
		var same bool
		switch {
		case key == "reservations":
			same = sameItems(dcimVal, keaVal, hosts.Same)
		case listFields[key]:
			same = sameItems(dcimVal, keaVal, sameAuthoredKeys)
		case key == "subnet":
			same = sameText(dcimVal, keaVal, parsePrefix)
		default:
			same = valuesEqual(dcimVal, keaVal)
		}
		if !same {
			delta[key] = map[string]any{"dcim": dcimVal, "kea": keaVal}
		}
	}
	return delta
}

// valuesEqual compares two values with Python's `==` semantics:
// numeric types of different Go kinds (int64 vs float64) compare
// equal when they hold the same value. Pure DCIM renders use int64
// (from the typed Scope fields); Kea responses arrive through
// json.Unmarshal which yields float64 for every number. Without
// this normalization every numeric field flags as drift.
func valuesEqual(a, b any) bool {
	if na, ok := asFloat64(a); ok {
		if nb, ok := asFloat64(b); ok {
			return na == nb
		}
	}
	return reflect.DeepEqual(a, b)
}

// asFloat64 returns (n, true) for every Go numeric kind. json.Number
// is included so callers that opt into UseNumber decoding round-trip
// through diff cleanly even though the default Unmarshal path uses
// float64.
func asFloat64(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case float32:
		return float64(t), true
	case int:
		return float64(t), true
	case int32:
		return float64(t), true
	case int64:
		return float64(t), true
	case json.Number:
		if f, err := t.Float64(); err == nil {
			return f, true
		}
	}
	return 0, false
}

// PersistDiffState writes a Result's status + delta into the scope
// row's last_diff_* columns. Mirrors persist_diff_state at
// services/dhcp_push.py:934. delta_json carries a value ONLY on
// status='drifted' — every other terminal state clears it so a
// stale delta doesn't mislead operators reading the LIST endpoint.
func PersistDiffState(ctx context.Context, q Querier, r Result) error {
	var deltaJSON json.RawMessage
	if r.Status == StatusDrifted && len(r.Delta) > 0 {
		b, err := json.Marshal(r.Delta)
		if err != nil {
			return fmt.Errorf("marshal delta: %w", err)
		}
		deltaJSON = b
	}
	statusStr := string(r.Status)
	return q.WriteDhcpScopeDiffState(ctx, dbq.WriteDhcpScopeDiffStateParams{
		ID:                r.ScopeID,
		LastDiffStatus:    &statusStr,
		LastDiffDeltaJSON: deltaJSON,
	})
}

// numericResultCode mirrors kea.numericResultCode but is duplicated
// here so the diff package has no internal dependency on kea —
// only the two Subnet*Get methods of *kea.Client.
func numericResultCode(v any) (int, bool) {
	switch t := v.(type) {
	case float64:
		return int(t), true
	case int:
		return t, true
	case int64:
		return int(t), true
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return int(n), true
		}
	}
	return 0, false
}

func truncate(b []byte, max int) string {
	if len(b) <= max {
		return string(b)
	}
	return string(b[:max]) + "...(truncated)"
}

// Silence "imported and not used" if time falls out of a future
// refactor; the package itself doesn't reference it today.
var _ = time.Now
