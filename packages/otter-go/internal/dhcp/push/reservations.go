package push

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/usg-dcim/packages/otter-go/internal/dhcp/hosts"
	"github.com/usg-dcim/packages/otter-go/internal/dhcp/kea"
)

// maxListedFailures bounds the reservations named in a push error.
const maxListedFailures = 5

// takeReservations removes the reservations from a rendered subnet and
// returns them. Kea rejects every subnetN-add and subnetN-update that has
// the key, even when the list is empty; they are sent separately.
func takeReservations(subnet map[string]any) []map[string]any {
	reservations, _ := subnet["reservations"].([]map[string]any)
	delete(subnet, "reservations")
	return reservations
}

// syncReservations makes the subnet's reservations in Kea's running
// configuration match want: DCIM owns the whole subnet, so hosts it does
// not know are removed. A failure on one reservation does not stop the
// others, but any failure makes the status non-ok. The message is set
// whenever something could not be done or checked.
func syncReservations(
	ctx context.Context, client KeaClient, ipFamily int32, keaID int64, want []map[string]any,
) (kea.Status, string) {
	have, err := readReservations(ctx, client, ipFamily, keaID)
	switch {
	case errors.Is(err, hosts.ErrNotSupported) && len(want) == 0:
		return kea.StatusOK, fmt.Sprintf("warning: could not check for leftover reservations: %s", err)
	case errors.Is(err, hosts.ErrNotSupported):
		return kea.StatusUnsupported, fmt.Sprintf(
			"the subnet was applied, but none of its %d reservation(s) were sent: %s", len(want), err)
	case err != nil:
		return kea.StatusError, fmt.Sprintf(
			"the subnet was applied, but its reservations were not updated: could not read them: %s", err)
	}

	remove, add := hosts.Plan(want, have)
	var failures []string
	done := 0
	// apply runs one command; it returns false when Kea is unreachable,
	// so that a long list does not wait for a timeout per entry.
	apply := func(verb string, h map[string]any, call func() ([]byte, error)) bool {
		typ, id := hosts.Identifier(h)
		resp, err := call()
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s %s %s: transport_error: %s", verb, typ, id, err))
			return false
		}
		if status, msg := kea.InterpretResponse(resp); status != kea.StatusOK {
			failures = append(failures, fmt.Sprintf("%s %s %s: %s", verb, typ, id, msg))
			return true
		}
		done++
		return true
	}
	reachable := true
	for _, h := range remove {
		if !reachable {
			break
		}
		typ, id := hosts.Identifier(h)
		reachable = apply("remove", h, func() ([]byte, error) {
			return client.ReservationDel(ctx, ipFamily, keaID, typ, id)
		})
	}
	for _, h := range add {
		if !reachable {
			break
		}
		reachable = apply("add", h, func() ([]byte, error) {
			return client.ReservationAdd(ctx, ipFamily, hosts.ForAdd(h, keaID))
		})
	}
	if len(failures) == 0 {
		return kea.StatusOK, ""
	}
	total := len(remove) + len(add)
	listed := failures
	if len(listed) > maxListedFailures {
		listed = append(listed[:maxListedFailures:maxListedFailures], "and more")
	}
	return kea.StatusError, fmt.Sprintf(
		"the subnet was applied, but %d of %d reservation change(s) were not: %s",
		total-done, total, strings.Join(listed, "; "))
}

func readReservations(ctx context.Context, client KeaClient, ipFamily int32, keaID int64) ([]map[string]any, error) {
	resp, err := client.ReservationGetAll(ctx, ipFamily, keaID)
	if err != nil {
		return nil, fmt.Errorf("transport_error: %w", err)
	}
	return hosts.Parse(resp)
}
