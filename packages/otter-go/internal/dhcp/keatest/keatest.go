// Package keatest is an in-memory stand-in for a Kea server with the
// subnet_cmds and host_cmds hooks loaded, for use in tests. Unlike a stub that replays
// a canned response, it keeps state, enforces the rules Kea enforces and
// answers in the formats Kea answers in.
//
// The behaviour is taken from Kea 3.0.0 (subnet_cmds.cc, pool.cc,
// cfg_option.cc, subnet.cc, host.cc, host_cmds) and checked against a running server:
// contract_test.go runs the same assertions against this fake and,
// when KEA_TEST_URL4 / KEA_TEST_URL6 are set, against a real Kea.
package keatest

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
)

const (
	resultSuccess     = 0
	resultError       = 1
	resultUnsupported = 2
	resultEmpty       = 3
)

// Server is an http.Handler that answers Kea's JSON commands. The zero
// value is ready to use and holds no subnets.
type Server struct {
	NoHostCmds      bool // host_cmds is not loaded
	FailConfigWrite bool // the config file cannot be written

	mu       sync.Mutex
	subnets  map[string][]map[string]any             // "subnet4" / "subnet6" → stored subnets, in Kea's format
	hosts    map[string]map[float64][]map[string]any // "4" / "6" → subnet id → hosts, in Kea's format
	commands []string
}

// Commands returns the names of the commands received so far, in order.
func (s *Server) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.commands)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Command   string         `json:"command"`
		Service   []string       `json:"service"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.commands = append(s.commands, req.Command)
	var resp map[string]any
	if op, ok := strings.CutPrefix(req.Command, "reservation-"); ok && !s.NoHostCmds && len(req.Service) == 1 {
		resp = s.handleHost(strings.TrimPrefix(req.Service[0], "dhcp"), op, req.Arguments)
	} else {
		resp = s.handle(req.Command, req.Arguments)
	}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode([]any{resp})
}

func (s *Server) handle(command string, args map[string]any) map[string]any {
	if s.subnets == nil {
		s.subnets = map[string][]map[string]any{}
	}
	if command == "config-write" && s.FailConfigWrite {
		return answer(resultError, "Error during config-write: Unable to open file /etc/kea/kea.conf for writing", nil)
	}
	if command == "config-write" {
		return answer(resultSuccess, "Configuration written successful", nil)
	}
	family, op, _ := strings.Cut(command, "-")
	if family != "subnet4" && family != "subnet6" {
		return answer(resultUnsupported, fmt.Sprintf("'%s' command not supported.", command), nil)
	}
	switch op {
	case "add", "update":
		return s.store(command, family, op, args)
	case "get":
		id, _ := args["id"].(float64)
		if i := s.indexByID(family, id); i >= 0 {
			return answer(resultSuccess, "Info about subnet returned",
				map[string]any{family: []any{s.subnets[family][i]}})
		}
		return answer(resultEmpty, fmt.Sprintf("No subnet with id %v found", id), nil)
	case "del":
		id, _ := args["id"].(float64)
		if i := s.indexByID(family, id); i >= 0 {
			s.subnets[family] = slices.Delete(s.subnets[family], i, i+1)
			delete(s.hosts[strings.TrimPrefix(family, "subnet")], id)
			return answer(resultSuccess, "subnet deleted", nil)
		}
		return answer(resultEmpty, fmt.Sprintf("no subnet with id %v found", id), nil)
	}
	return answer(resultUnsupported, fmt.Sprintf("'%s' command not supported.", command), nil)
}

func (s *Server) store(command, family, op string, args map[string]any) map[string]any {
	list, _ := args[family].([]any)
	if len(args) != 1 || len(list) != 1 {
		return answer(resultError, "invalid number of subnets specified for the '"+command+"' command. Expected one subnet", nil)
	}
	in, ok := list[0].(map[string]any)
	if !ok {
		return answer(resultError, "invalid subnet information specified for the '"+command+"' command. Expected a map", nil)
	}
	// Presence is enough: Kea rejects an empty list too.
	if _, present := in["reservations"]; present {
		return answer(resultError, "must not specify host reservations with '"+command+"'", nil)
	}
	id, _ := in["id"].(float64)
	existing := s.indexByID(family, id)
	if op == "update" && existing < 0 {
		return answer(resultError, fmt.Sprintf("Can't find subnet '%v' to update", id), nil)
	}
	if op == "add" && existing >= 0 {
		return answer(resultError, fmt.Sprintf("ID of the new subnet '%v' is already in use", id), nil)
	}
	for i, other := range s.subnets[family] {
		if i != existing && other["subnet"] == in["subnet"] {
			return answer(resultError, fmt.Sprintf("subnet with the prefix of '%v' already exists", in["subnet"]), nil)
		}
	}
	out, err := asKeaReportsSubnet(family, in)
	if err != nil {
		return answer(resultError, err.Error(), nil)
	}
	if existing >= 0 {
		s.subnets[family][existing] = out
	} else {
		s.subnets[family] = append(s.subnets[family], out)
	}
	return answer(resultSuccess, "subnet stored", map[string]any{
		"subnets": []any{map[string]any{"id": id, "subnet": in["subnet"]}},
	})
}

func (s *Server) indexByID(family string, id float64) int {
	return slices.IndexFunc(s.subnets[family], func(m map[string]any) bool { return m["id"] == id })
}

func answer(result int, text string, args map[string]any) map[string]any {
	out := map[string]any{"result": result, "text": text}
	if args != nil {
		out["arguments"] = args
	}
	return out
}

// asKeaReportsSubnet converts a submitted subnet to what subnetN-get
// returns for it: canonical pools and prefixes, defaults filled in on
// the subnet and on every list item, and no reservations key.
func asKeaReportsSubnet(family string, in map[string]any) (map[string]any, error) {
	out := map[string]any{
		"allocator": "iterative", "cache-threshold": 0.25, "store-extended-info": false,
		"relay": map[string]any{"ip-addresses": []any{}},
	}
	for k, v := range in {
		out[k] = v
	}
	if v, ok := in["valid-lifetime"]; ok {
		out["min-valid-lifetime"], out["max-valid-lifetime"] = v, v
	}
	pools := []any{}
	for _, p := range maps(in["pools"]) {
		text, err := canonicalPool(fmt.Sprint(p["pool"]))
		if err != nil {
			return nil, err
		}
		pools = append(pools, map[string]any{"pool": text, "option-data": []any{}})
	}
	out["pools"] = pools

	options := []any{}
	for _, o := range maps(in["option-data"]) {
		opt, err := asKeaReportsOption(family, o)
		if err != nil {
			return nil, err
		}
		options = append(options, opt)
	}
	out["option-data"] = options

	if family == "subnet6" {
		pd := []any{}
		for _, p := range maps(in["pd-pools"]) {
			addr, err := netip.ParseAddr(fmt.Sprint(p["prefix"]))
			if err != nil {
				return nil, err
			}
			pd = append(pd, map[string]any{
				"prefix": addr.String(), "prefix-len": p["prefix-len"],
				"delegated-len": p["delegated-len"], "option-data": []any{},
			})
		}
		out["pd-pools"] = pd
	}
	return out, nil
}

func maps(v any) []map[string]any {
	list, _ := v.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// canonicalPool mirrors Pool4/Pool6::toElement: "network/len" when the
// range is exactly one prefix, else "first-last" without spaces.
func canonicalPool(text string) (string, error) {
	firstText, lastText, isRange := strings.Cut(text, "-")
	if !isRange {
		p, err := netip.ParsePrefix(strings.TrimSpace(text))
		return p.String(), err
	}
	first, err := netip.ParseAddr(strings.TrimSpace(firstText))
	if err != nil {
		return "", err
	}
	last, err := netip.ParseAddr(strings.TrimSpace(lastText))
	if err != nil {
		return "", err
	}
	a, b := first.AsSlice(), last.AsSlice()
	for bits := 0; bits <= first.BitLen(); bits++ {
		if isWholePrefix(a, b, bits) {
			return fmt.Sprintf("%s/%d", first, bits), nil
		}
	}
	return first.String() + "-" + last.String(), nil
}

// isWholePrefix reports whether a and b agree on the first n bits and
// are then all zeros and all ones respectively.
func isWholePrefix(a, b []byte, n int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) * 8 {
		mask := byte(1) << (7 - i%8)
		bitA, bitB := a[i/8]&mask != 0, b[i/8]&mask != 0
		if i < n && bitA != bitB || i >= n && (bitA || !bitB) {
			return false
		}
	}
	return true
}

// optionNames holds the few standard definitions the tests use. An
// option Kea has no definition for is handled as raw hex.
var optionNames = map[string]map[float64]string{
	"subnet4": {3: "routers", 6: "domain-name-servers", 15: "domain-name"},
	"subnet6": {23: "dns-servers", 24: "domain-search"},
}

func asKeaReportsOption(family string, in map[string]any) (map[string]any, error) {
	code, hasCode := in["code"].(float64)
	if !hasCode {
		for c, name := range optionNames[family] {
			if name == in["name"] {
				code, hasCode = c, true
			}
		}
	}
	if !hasCode {
		return nil, fmt.Errorf("definition for the option '%v' does not exist", in["name"])
	}
	space := "dhcp4"
	if family == "subnet6" {
		space = "dhcp6"
	}
	if v, ok := in["space"]; ok {
		space = fmt.Sprint(v)
	}
	out := map[string]any{
		"space": space, "code": code, "csv-format": true, "data": in["data"],
		"always-send": false, "never-send": false,
	}
	if name, defined := optionNames[family][code]; defined {
		out["name"] = name
		return out, nil
	}
	raw, err := hex.DecodeString(strings.ReplaceAll(fmt.Sprint(in["data"]), ":", ""))
	if err != nil {
		return nil, fmt.Errorf("option data is not a valid string of hexadecimal digits: %v", in["data"])
	}
	out["csv-format"] = false
	out["data"] = strings.ToUpper(hex.EncodeToString(raw))
	return out, nil
}
