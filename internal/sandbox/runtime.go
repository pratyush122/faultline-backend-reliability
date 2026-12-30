package sandbox

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"

	"github.com/docker/docker/api/types/system"
	"github.com/docker/docker/client"
)

// RuntimeProfile describes a supported container/microVM isolation backend for target apps.
type RuntimeProfile struct {
	Name          string `json:"name"`           // "docker", "gvisor", "kata", "firecracker"
	OCIRuntime    string `json:"oci_runtime"`    // Docker HostConfig.Runtime value ("" = daemon default)
	IsolationTier string `json:"isolation_tier"` // "standard_container", "userspace_kernel_sandbox", "microvm_hardware_isolated"
	RequiresKVM   bool   `json:"requires_kvm"`
	Description   string `json:"description"`
}

var runtimeProfiles = map[string]RuntimeProfile{
	"docker": {
		Name:          "docker",
		OCIRuntime:    "",
		IsolationTier: "standard_container",
		RequiresKVM:   false,
		Description:   "Standard hardened Docker OCI container (trusted local/CI code only).",
	},
	"gvisor": {
		Name:          "gvisor",
		OCIRuntime:    "runsc",
		IsolationTier: "userspace_kernel_sandbox",
		RequiresKVM:   false,
		Description:   "gVisor (runsc) user-space kernel interception for stronger untrusted isolation.",
	},
	"kata": {
		Name:          "kata",
		OCIRuntime:    "kata-runtime",
		IsolationTier: "microvm_hardware_isolated",
		RequiresKVM:   true,
		Description:   "Kata Containers lightweight VM isolation (requires Linux KVM).",
	},
	"firecracker": {
		Name:          "firecracker",
		OCIRuntime:    "kata-fc",
		IsolationTier: "microvm_hardware_isolated",
		RequiresKVM:   true,
		Description:   "Firecracker microVM isolation via Kata-Firecracker shim (requires Linux KVM).",
	},
}

// ResolveRuntime maps a Faultline sandbox.runtime name to its OCI RuntimeProfile.
func ResolveRuntime(name string) (RuntimeProfile, error) {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		key = "docker"
	}
	prof, ok := runtimeProfiles[key]
	if !ok {
		return RuntimeProfile{}, fmt.Errorf("unsupported sandbox runtime %q (expected docker, gvisor, kata, or firecracker)", name)
	}
	return prof, nil
}

// VerifyRuntimeAvailable fails closed when a non-default runtime (gvisor, kata, firecracker)
// is not registered on the Docker daemon — never silently downgrading to runc.
func VerifyRuntimeAvailable(ctx context.Context, cli *client.Client, profile RuntimeProfile) error {
	if profile.OCIRuntime == "" {
		return nil
	}
	info, err := cli.Info(ctx)
	if err != nil {
		return fmt.Errorf("query docker runtimes for %s (%s): %w", profile.Name, profile.OCIRuntime, err)
	}
	return checkRuntimeInMap(profile, info.Runtimes)
}

func checkRuntimeInMap[T any](profile RuntimeProfile, runtimes map[string]T) error {
	return checkRuntimeInMapForHost(profile, runtimes, runtime.GOOS, os.Stat)
}

func checkRuntimeInMapForHost[T any](profile RuntimeProfile, runtimes map[string]T, goos string, statFn func(string) (os.FileInfo, error)) error {
	if profile.OCIRuntime == "" {
		return nil
	}
	if rt, ok := runtimes[profile.OCIRuntime]; ok {
		switch r := any(rt).(type) {
		case system.RuntimeWithStatus:
			if strings.TrimSpace(r.Path) == "" {
				return fmt.Errorf("requested runtime %q requires OCI runtime %q, which has an empty executable path on this host; refusing insecure fallback",
					profile.Name, profile.OCIRuntime)
			}
		case system.Runtime:
			if strings.TrimSpace(r.Path) == "" {
				return fmt.Errorf("requested runtime %q requires OCI runtime %q, which has an empty executable path on this host; refusing insecure fallback",
					profile.Name, profile.OCIRuntime)
			}
		}
		if profile.RequiresKVM && goos == "linux" {
			if _, err := statFn("/dev/kvm"); err != nil {
				return fmt.Errorf("requested runtime %q requires /dev/kvm on Linux, which is unavailable (%w); refusing insecure fallback",
					profile.Name, err)
			}
		}
		return nil
	}
	available := make([]string, 0, len(runtimes))
	for k := range runtimes {
		available = append(available, k)
	}
	sort.Strings(available)
	return fmt.Errorf("requested runtime %q requires OCI runtime %q, which is not registered on this host (available: %v); refusing insecure fallback",
		profile.Name, profile.OCIRuntime, available)
}

// ListAvailableRuntimes returns sorted OCI runtime names registered on the Docker daemon.
func ListAvailableRuntimes(ctx context.Context, cli *client.Client) ([]string, error) {
	info, err := cli.Info(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(info.Runtimes))
	for k := range info.Runtimes {
		names = append(names, k)
	}
	sort.Strings(names)
	return names, nil
}
