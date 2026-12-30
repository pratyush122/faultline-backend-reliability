package sandbox

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/system"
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
	if err := checkRuntimeInMap(gvisor, map[string]system.RuntimeWithStatus{"runsc": {}}); err == nil || !strings.Contains(err.Error(), "empty executable path") {
		t.Fatalf("expected empty Runtime.Path error, got: %v", err)
	}
	if err := checkRuntimeInMap(gvisor, map[string]system.RuntimeWithStatus{"runsc": {Runtime: system.Runtime{Path: "/usr/bin/runsc"}}}); err != nil {
		t.Fatalf("expected non-empty Runtime.Path to pass, got: %v", err)
	}
	kata, _ := ResolveRuntime("kata")
	if err := checkRuntimeInMapForHost(kata, map[string]system.RuntimeWithStatus{"kata-runtime": {Runtime: system.Runtime{Path: "/usr/bin/kata-runtime"}}}, "linux", func(string) (os.FileInfo, error) {
		return nil, errors.New("no such file")
	}); err == nil || !strings.Contains(err.Error(), "/dev/kvm") {
		t.Fatalf("expected missing /dev/kvm error on Linux for kata, got: %v", err)
	}
	if err := checkRuntimeInMapForHost(kata, map[string]system.RuntimeWithStatus{"kata-runtime": {Runtime: system.Runtime{Path: "/usr/bin/kata-runtime"}}}, "linux", func(string) (os.FileInfo, error) {
		return nil, nil
	}); err != nil {
		t.Fatalf("expected kata check with /dev/kvm present to pass, got: %v", err)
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
