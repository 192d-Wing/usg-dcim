// Comparison of the list-shaped subnet fields. Kea does not echo back
// what it was sent: it adds default keys to every item (always-send,
// never-send, csv-format, space, option-data, ...) and rewrites pools,
// addresses and raw option data in its own notation.
package diff

import (
	"fmt"
	"net/netip"
	"strings"
)

// sameItems reports whether the two lists describe the same items in any
// order. Each DCIM item must pair with a Kea item of its own, and none
// may be left over on either side. nil and an empty list are the same.
func sameItems(dcim, kea any, sameItem func(dcim, kea map[string]any) bool) bool {
	want, okWant := itemsOf(dcim)
	got, okGot := itemsOf(kea)
	if !okWant || !okGot || len(want) != len(got) {
		return false
	}
	// Bipartite matching. Taking the first match is not enough: an item
	// that states only a name can match a Kea item that a more specific
	// one needs.
	pairedWith := make([]int, len(got)) // index into want, or -1
	for i := range pairedWith {
		pairedWith[i] = -1
	}
	var pair func(w int, tried []bool) bool
	pair = func(w int, tried []bool) bool {
		for g := range got {
			if tried[g] || !sameItem(want[w], got[g]) {
				continue
			}
			tried[g] = true
			if pairedWith[g] < 0 || pair(pairedWith[g], tried) {
				pairedWith[g] = w
				return true
			}
		}
		return false
	}
	for w := range want {
		if !pair(w, make([]bool, len(got))) {
			return false
		}
	}
	return true
}

// itemsOf accepts the list types that occur here: the renderer's
// []map[string]any and json.Unmarshal's []any.
func itemsOf(v any) ([]map[string]any, bool) {
	switch list := v.(type) {
	case nil:
		return nil, true
	case []map[string]any:
		return list, true
	case []any:
		out := make([]map[string]any, len(list))
		for i, item := range list {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, false
			}
			out[i] = m
		}
		return out, true
	}
	return nil, false
}

// sameAuthoredKeys compares only the keys DCIM set on the item.
func sameAuthoredKeys(dcim, kea map[string]any) bool {
	for key, want := range dcim {
		got := kea[key]
		var same bool
		switch key {
		case "pool":
			same = sameText(want, got, parseRange)
		case "prefix":
			same = sameText(want, got, netip.ParseAddr)
		case "data":
			same = valuesEqual(want, got) ||
				kea["csv-format"] == false && sameText(want, got, parseHex)
		default:
			same = valuesEqual(want, got)
		}
		if !same {
			return false
		}
	}
	return true
}

// sameText reports whether two strings are equal, or parse to the same
// value.
func sameText[T comparable](a, b any, parse func(string) (T, error)) bool {
	textA, okA := a.(string)
	textB, okB := b.(string)
	if !okA || !okB {
		return false
	}
	if textA == textB {
		return true
	}
	valueA, errA := parse(textA)
	valueB, errB := parse(textB)
	return errA == nil && errB == nil && valueA == valueB
}

// parseRange reads a pool as Kea writes it ("first-last", or
// "network/len" when the range is exactly one prefix) or as DCIM does
// ("first - last") and returns its first and last address.
func parseRange(s string) ([2]netip.Addr, error) {
	first, last, isRange := strings.Cut(s, "-")
	if !isRange {
		p, err := parsePrefix(s)
		if err != nil {
			return [2]netip.Addr{}, err
		}
		return [2]netip.Addr{p.Addr(), lastAddr(p)}, nil
	}
	a, err := netip.ParseAddr(strings.TrimSpace(first))
	if err != nil {
		return [2]netip.Addr{}, err
	}
	b, err := netip.ParseAddr(strings.TrimSpace(last))
	return [2]netip.Addr{a, b}, err
}

func parsePrefix(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(strings.TrimSpace(s))
	return p.Masked(), err
}

// lastAddr returns the highest address in p.
func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Addr().AsSlice()
	for bit := p.Bits(); bit < len(b)*8; bit++ {
		b[bit/8] |= 1 << (7 - bit%8)
	}
	addr, _ := netip.AddrFromSlice(b)
	return addr
}

// parseHex reads option data that Kea holds as raw bytes. Kea returns
// plain uppercase digits; it accepts either case, an 0x prefix, and
// bytes separated by colons or spaces.
func parseHex(s string) (string, error) {
	s = strings.ToUpper(strings.TrimSpace(s))
	var out strings.Builder
	for _, group := range strings.FieldsFunc(strings.TrimPrefix(s, "0X"), func(r rune) bool { return r == ':' || r == ' ' }) {
		if strings.Trim(group, "0123456789ABCDEF") != "" {
			return "", fmt.Errorf("not hexadecimal: %q", s)
		}
		if len(group)%2 == 1 {
			out.WriteByte('0')
		}
		out.WriteString(group)
	}
	return out.String(), nil
}
