package protocol

import "github.com/Masterminds/semver/v3"

// ReleaseDirection compares release precedence. Custom build labels have no defined order.
func ReleaseDirection(installed, target string) string {
	if installed == target {
		return ""
	}
	current, currentErr := semver.NewVersion(installed)
	next, nextErr := semver.NewVersion(target)
	if currentErr != nil || nextErr != nil {
		return "switch"
	}
	switch next.Compare(current) {
	case 1:
		return "update"
	case -1:
		return "rollback"
	default:
		return ""
	}
}

// VersionActionProblem reports a directional mismatch for standard updates and rollbacks.
// Exact-target retries may still need the original task's receipt after a restart.
func VersionActionProblem(installed, target, action string) string {
	if (action != "update" && action != "rollback") || installed == "" || installed == target {
		return ""
	}
	switch ReleaseDirection(installed, target) {
	case "update":
		if action == "rollback" {
			return "目标版本高于已安装版本，请选择「更新版本」"
		}
	case "rollback":
		if action == "update" {
			return "目标版本低于已安装版本，请选择「回退版本」"
		}
	case "":
		return "目标与已安装版本的优先级相同"
	}
	return ""
}
