package sandbox

import (
	"strings"
	"testing"
)

func TestResolveRuntimeProfiles(t *testing.T) {
	cases := map[string]string{
		"":            "",
		"docker":      "",
		"gvisor":      "runsc",
		"kata":        "kata-runtime",
		"firecracker": "kata-fc",
	}
	for input, wantOCI := range cases {
		p, err := ResolveRuntime(input)
		if err != nil {
			t.Fatalf("ResolveRuntime(%q) failed: %v", input, err)
		}
		if p.OCIRuntime != wantOCI {
			t.Fatalf("ResolveRuntime(%q).OCIRuntime = %q, want %q", input, p.OCIRuntime, wantOCI)
		}
	}
	if _, err := ResolveRuntime("untrusted-vm"); err == nil {
		t.Fatal("expected unsupported runtime to fail")
	}
}

func TestCheckRuntimeInMapFailClosed(t *testing.T) {
	gvisor, _ := ResolveRuntime("gvisor")
	if err := checkRuntimeInMap(gvisor, map[string]struct{}{"runc": {}}); err == nil || !strings.Contains(err.Error(), "refusing insecure fallback") {
		t.Fatalf("expected fail-closed error when runsc missing, got: %v", err)
	}
	if err := checkRuntimeInMap(gvisor, map[string]struct{}{"runc": {}, "runsc": {}}); err != nil {
		t.Fatalf("expected runsc check to pass, got: %v", err)
	}
}

func TestBuildHardenedHostConfigWithRuntime(t *testing.T) {
	hc := BuildHardenedHostConfigWithRuntime(1.0, 256<<20, 128, true, nil, "runsc")
	if hc.Runtime != "runsc" {
		t.Fatalf("expected Runtime=runsc, got %q", hc.Runtime)
	}
	if hc.Privileged {
		t.Fatal("Privileged must remain false")
	}
	if len(hc.CapDrop) != 1 || hc.CapDrop[0] != "ALL" {
		t.Fatalf("expected CapDrop ALL, got %v", hc.CapDrop)
	}
}
