package protocol

import "errors"

const ExecutorVersionHeader = "X-PTO-Executor-Version"
const ExecutorManagedHeader = "X-PTO-Executor-Managed"
const ExecutorUpdatesHeader = "X-PTO-Executor-Updates"
const MaxExecutorUnit = 64 << 10

func PlatformTool(id string) bool {
	return id == CenterTool || id == AgentTool || id == ExecutorTool
}

// These paths are the entire writable unit contract for an executor release.
// The independent updater and its activation units belong to the bootstrap.
func ExecutorUnitNames() []string {
	return []string{"pto-executor.service", "pto-executor.socket", "pto-managed@.service", "pto-maint-.service.d/80-pto-update-proxy.conf"}
}

func validateExecutorUnits(tool string, units map[string][]byte) error {
	if tool != ExecutorTool {
		if len(units) != 0 {
			return errors.New("systemd files require an executor release")
		}
		return nil
	}
	names := ExecutorUnitNames()
	if len(units) != len(names) {
		return errors.New("incomplete or unexpected executor unit set")
	}
	for _, name := range names {
		if len(units[name]) == 0 || len(units[name]) > MaxExecutorUnit {
			return errors.New("missing or oversized executor unit: " + name)
		}
	}
	return nil
}

func NewExecutorRelease(version string, binaries [][]byte, units map[string][]byte) (Release, error) {
	if err := validateExecutorUnits(ExecutorTool, units); err != nil {
		return Release{}, err
	}
	r, err := newNativeRelease(ExecutorTool, executorManifest, version, binaries)
	r.ExecutorUnits = units
	return r, err
}

func (r Release) ExecutorImage(platform string) ([]byte, error) {
	return r.nativeImage(ExecutorTool, platform)
}
