// Package clientip decides which address a request came from. Sign-in
// limits count by it and audit rows record it.
//
// DCIM_TRUSTED_PROXIES selects how, for otter-go and lir alike:
//
//	unset           the last X-Forwarded-For entry, written by the proxy
//	                nearest to us; without a valid one, the TCP peer
//	10.0.0.0/8,...  proxies to skip. A peer outside the list is the
//	                client; otherwise X-Forwarded-For is read from right to
//	                left up to the first address outside the list
//	none            always the TCP peer
//
// List only the proxies' own addresses. A listed address is skipped and
// the entry to its left is used, which the client may have written. A
// listed network therefore must not hold clients, nor an address that
// replaces the client's on the way, such as a node's or a pod gateway's.
//
// POAM: callers that reach the service without passing a proxy are trusted
// to name the address: all of them without a list, those in a listed
// network with one.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AU-3 (Content of Audit Records) — source address as seen by a proxy, not as claimed by the client
package clientip

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/go-chi/chi/v5/middleware"

	"github.com/usg-dcim/packages/shared-go/env"
)

const envTrustedProxies = "DCIM_TRUSTED_PROXIES"

// FromEnv is New with the value of DCIM_TRUSTED_PROXIES. It logs which
// addresses will be used, or why the value is invalid.
func FromEnv(log *slog.Logger) (func(http.Handler) http.Handler, error) {
	value := strings.TrimSpace(env.String(envTrustedProxies, ""))
	mw, err := New(value)
	if err != nil {
		log.Error("trusted_proxies_invalid", "err", err)
		return nil, err
	}
	source := "first X-Forwarded-For address from the right that is not a trusted proxy"
	switch value {
	case "":
		source = "last X-Forwarded-For address"
	case "none":
		source = "TCP peer"
	}
	log.Info("client_address", "source", source, "trusted_proxies", value)
	return mw, nil
}

// New returns the middleware for a DCIM_TRUSTED_PROXIES value. It leaves
// r.RemoteAddr alone; read the result with From.
func New(value string) (func(http.Handler) http.Handler, error) {
	switch value = strings.TrimSpace(value); value {
	case "":
		return middleware.ClientIPFromXFFTrustedProxies(1), nil
	case "none":
		return middleware.ClientIPFromRemoteAddr, nil
	}
	var cidrs []string
	for _, v := range strings.Split(value, ",") {
		v = strings.TrimSpace(v)
		p, err := netip.ParsePrefix(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not a CIDR such as 10.0.0.0/8", envTrustedProxies, v)
		}
		if p.Addr().Is4In6() {
			// Addresses are compared as plain IPv4, so it would never match.
			return nil, fmt.Errorf("%s: write %q as an IPv4 CIDR", envTrustedProxies, v)
		}
		cidrs = append(cidrs, v)
	}
	return middleware.ClientIPFromXFF(cidrs...), nil // panics on what was refused above
}

// From returns the client address: the one the middleware found, else the
// TCP peer.
func From(r *http.Request) string {
	if ip := middleware.GetClientIP(r.Context()); ip != "" {
		return ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap().String()
	}
	return host
}
