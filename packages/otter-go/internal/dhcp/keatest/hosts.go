package keatest

import (
	"encoding/hex"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// handleHost answers the reservation-* commands of the host_cmds hook on
// a server without a hosts database, where only the "memory" target works.
func (s *Server) handleHost(family, op string, args map[string]any) map[string]any {
	target, _ := args["operation-target"].(string)
	id, _ := args["subnet-id"].(float64)
	host, _ := args["reservation"].(map[string]any)
	if op == "add" {
		id, _ = host["subnet-id"].(float64)
		if target != "memory" {
			return answer(resultError, "Host database not available, cannot add host.", nil)
		}
	}
	i := s.indexByID("subnet"+family, id)
	if i < 0 {
		return answer(resultError, fmt.Sprintf("IPv%s subnet with ID of '%v' is not configured", family, id), nil)
	}
	stored := s.hosts[family][id]
	switch op {
	case "get-all":
		result := resultSuccess
		if len(stored) == 0 {
			result = resultEmpty
		}
		return answer(result, fmt.Sprintf("%d IPv%s host(s) found.", len(stored), family),
			map[string]any{"hosts": append([]map[string]any{}, stored...)})
	case "add":
		subnet, _ := s.subnets["subnet"+family][i]["subnet"].(string)
		h, err := asKeaReportsHost(family, subnet, host)
		if err != nil {
			return answer(resultError, err.Error(), nil)
		}
		if slices.ContainsFunc(stored, func(o map[string]any) bool { return sameIdentifier(o, h) }) {
			return answer(resultError, "failed to add new host as this host has already been added", nil)
		}
		if s.hosts == nil {
			s.hosts = map[string]map[float64][]map[string]any{"4": {}, "6": {}}
		}
		s.hosts[family][id] = append(stored, h)
		return answer(resultSuccess, "Host added.", nil)
	case "del":
		if target != "memory" {
			return answer(resultError, "Unable to delete a host because there is no hosts-database configured.", nil)
		}
		typ, _ := args["identifier-type"].(string)
		text, err := canonicalIdentifier(typ, args["identifier"])
		if err != nil {
			return answer(resultError, err.Error(), nil)
		}
		n := slices.IndexFunc(stored, func(o map[string]any) bool { return o[typ] == text })
		if n < 0 {
			return answer(resultEmpty, "Host not deleted (not found).", nil)
		}
		s.hosts[family][id] = slices.Delete(slices.Clone(stored), n, n+1)
		return answer(resultSuccess, "Host deleted.", nil)
	}
	return answer(resultUnsupported, "'reservation-"+op+"' command not supported.", nil)
}

var identifierTypes = []string{"hw-address", "duid", "client-id"}

func sameIdentifier(a, b map[string]any) bool {
	for _, t := range identifierTypes {
		if a[t] != b[t] {
			return false
		}
	}
	return true
}

// canonicalIdentifier mirrors Kea: colons are the only separator it
// accepts; it reports MACs and DUIDs with them and other types without.
func canonicalIdentifier(typ string, v any) (string, error) {
	text := fmt.Sprint(v)
	groups := strings.Split(text, ":")
	for i, g := range groups {
		if len(g)%2 == 1 {
			groups[i] = "0" + g
		}
	}
	raw, err := hex.DecodeString(strings.Join(groups, ""))
	if err != nil || len(raw) == 0 {
		return "", fmt.Errorf("invalid host identifier value '%s'", text)
	}
	if typ != "hw-address" && typ != "duid" {
		return strings.ToUpper(hex.EncodeToString(raw)), nil
	}
	parts := make([]string, len(raw))
	for i, b := range raw {
		parts[i] = hex.EncodeToString([]byte{b})
	}
	return strings.Join(parts, ":"), nil
}

func asKeaReportsHost(family, subnet string, in map[string]any) (map[string]any, error) {
	name, _ := in["hostname"].(string)
	out := map[string]any{
		"subnet-id": in["subnet-id"], "hostname": strings.ToLower(name),
		"client-classes": []any{}, "option-data": []any{},
	}
	for _, t := range identifierTypes {
		if v, ok := in[t]; ok {
			text, err := canonicalIdentifier(t, v)
			if err != nil {
				return nil, err
			}
			out[t] = text
		}
	}
	prefix, err := netip.ParsePrefix(subnet)
	if err != nil {
		return nil, err
	}
	address := func(v any) (string, error) {
		a, err := netip.ParseAddr(fmt.Sprint(v))
		if err == nil && !prefix.Contains(a) {
			err = fmt.Errorf("specified reservation '%s' is not matching the IPv%s subnet prefix '%s'", a, family, prefix)
		}
		return a.String(), err
	}
	if family == "4" {
		out["next-server"], out["server-hostname"], out["boot-file-name"] = "0.0.0.0", "", ""
		if v, ok := in["ip-address"]; ok {
			if out["ip-address"], err = address(v); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	addrs := []any{}
	list, _ := in["ip-addresses"].([]any)
	for _, v := range list {
		a, err := address(v)
		if err != nil {
			return nil, err
		}
		addrs = append(addrs, a)
	}
	out["ip-addresses"], out["prefixes"] = addrs, []any{}
	return out, nil
}
