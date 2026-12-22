// Package hosts compares a scope's reservations with the ones a Kea
// server holds for the same subnet. Push uses it to decide what to
// change, diff to decide what has drifted, so the two always agree.
//
// Both sides use Kea's reservation objects: DCIM's as rendered by
// bundle.RenderReservationsV4/V6, Kea's as returned by
// reservation-get-all.
package hosts

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/usg-dcim/packages/otter-go/internal/dhcp/kea"
)

// identifierTypes are the keys Kea may identify a host by. DCIM only
// writes the first two; the others occur on hosts made outside DCIM.
var identifierTypes = []string{"hw-address", "duid", "circuit-id", "client-id", "flex-id"}

// ErrNotSupported means the server does not have the host_cmds hook
// library loaded, so its reservations can be neither read nor changed.
var ErrNotSupported = errors.New("Kea does not have the host_cmds hook library loaded")

// Parse reads a reservation-get-all response. A subnet without
// reservations yields an empty list.
func Parse(raw []byte) ([]map[string]any, error) {
	switch status, msg := kea.InterpretResponse(raw); status {
	case kea.StatusOK:
	case kea.StatusUnsupported:
		return nil, ErrNotSupported
	default:
		return nil, errors.New(msg)
	}
	var entries []struct {
		Arguments *struct {
			Hosts []map[string]any `json:"hosts"`
		} `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("unexpected reservation-get-all response: %w", err)
	}
	if entries[0].Arguments == nil {
		if kea.IsEmptyResult(raw) {
			return []map[string]any{}, nil
		}
		return nil, errors.New("unexpected reservation-get-all response: no arguments")
	}
	return entries[0].Arguments.Hosts, nil
}

// Skipped returns how many of a scope's stored reservations the renderer
// left out because they have no address or no identifier.
func Skipped(stored json.RawMessage, rendered int) int {
	if len(stored) == 0 {
		return 0
	}
	var list []json.RawMessage
	if err := json.Unmarshal(stored, &list); err != nil {
		return 1
	}
	return len(list) - rendered
}

// Identifier returns the type and value a host is identified by, as
// written in h. Both are empty if it has none.
func Identifier(h map[string]any) (typ, value string) {
	for _, t := range identifierTypes {
		if v, ok := h[t].(string); ok && v != "" {
			return t, v
		}
	}
	return "", ""
}

// Same reports whether Kea's host is what DCIM wants: same identifier,
// addresses and hostname. Notation does not matter, and fields DCIM
// cannot express, such as per-host options, are ignored.
func Same(dcim, inKea map[string]any) bool {
	return key(dcim) == key(inKea) &&
		addresses(dcim) == addresses(inKea) &&
		hostname(dcim) == hostname(inKea)
}

// Plan returns the changes that turn have, Kea's hosts, into want,
// DCIM's. Apply every removal before the first addition: a changed host
// is in both lists, and hosts may have swapped addresses.
func Plan(want, have []map[string]any) (remove, add []map[string]any) {
	byKey := make(map[string]map[string]any, len(have))
	for _, h := range have {
		byKey[key(h)] = h
	}
	kept := make(map[string]bool, len(want))
	for _, w := range want {
		k := key(w)
		// A second reservation for the same identifier is always an
		// addition, so that Kea's refusal gets reported.
		if h, ok := byKey[k]; ok && !kept[k] && Same(w, h) {
			kept[k] = true
			continue
		}
		add = append(add, w)
	}
	for _, h := range have {
		if !kept[key(h)] {
			remove = append(remove, h)
		}
	}
	return remove, add
}

// ForAdd returns the reservation-add argument for a rendered host. The
// identifier is rewritten with colons, the only separator Kea accepts.
func ForAdd(h map[string]any, subnetID int64) map[string]any {
	out := make(map[string]any, len(h)+1)
	for k, v := range h {
		out[k] = v
	}
	out["subnet-id"] = subnetID
	if typ, value := Identifier(h); typ != "" {
		out[typ] = strings.Join(octets(value), ":")
	}
	return out
}

// key identifies a host independently of notation.
func key(h map[string]any) string {
	typ, value := Identifier(h)
	return typ + "=" + strings.Join(octets(value), "")
}

// octets splits "00:1A:2", "00-1a-02" or "001a02" into lower-case
// two-digit groups. Text that is not hexadecimal is split the same way
// and left for Kea to reject.
func octets(s string) []string {
	var out []string
	for _, group := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return r == ':' || r == '-' || r == '.' || r == ' '
	}) {
		if len(group)%2 == 1 {
			group = "0" + group
		}
		for ; group != ""; group = group[2:] {
			out = append(out, group[:2])
		}
	}
	return out
}

// addresses returns the host's addresses in canonical, comparable form.
// DCIM reserves exactly one address, so order needs no handling.
func addresses(h map[string]any) string {
	list, _ := h["ip-addresses"].([]any)
	if v, ok := h["ip-address"]; ok {
		list = []any{v}
	}
	texts := make([]string, len(list))
	for i, v := range list {
		texts[i] = fmt.Sprint(v)
		if a, err := netip.ParseAddr(texts[i]); err == nil {
			texts[i] = a.String()
		}
	}
	return strings.Join(texts, ",")
}

// hostname treats a missing name and Kea's default "" alike. Names are
// case-insensitive, and Kea stores them in lower case.
func hostname(h map[string]any) string {
	name, _ := h["hostname"].(string)
	return strings.ToLower(name)
}
