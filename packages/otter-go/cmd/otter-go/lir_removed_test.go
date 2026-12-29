package main

import (
	"os/exec"
	"strings"
	"testing"
)

// The LIR API is served by cmd/lir only. A route here would need its
// handlers, so otter-go must not depend on internal/lir at all.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: CM-7 (Least Functionality) — otter-go does not serve the LIR API
func TestNoLIRDependency(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	const internal = "github.com/usg-dcim/packages/otter-go/internal/"
	seen := false
	for _, pkg := range strings.Fields(string(out)) {
		if pkg == internal+"lir" || strings.HasPrefix(pkg, internal+"lir/") {
			t.Errorf("otter-go depends on %s", pkg)
		}
		seen = seen || pkg == internal+"ipam"
	}
	if !seen {
		t.Error("go list did not name internal/ipam, so this test checks nothing")
	}
}
