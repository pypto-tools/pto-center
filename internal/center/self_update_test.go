package center

import "testing"

func TestCenterReleaseAction(t *testing.T) {
	for _, tt := range []struct{ running, target, want string }{
		{"v0.2.2", "v0.2.0", "rollback"},
		{"v0.2.2", "v0.2.10", "update"},
		{"v0.2.10", "v0.2.2", "rollback"},
		{"v2", "v10", "update"},
		{"v1.0.0-rc.2", "v1.0.0-rc.10", "update"},
		{"v1.0.0-rc.10", "v1.0.0", "update"},
		{"v1.0.0", "v1.0.0-rc.10", "rollback"},
		{"v0.2.2", "v0.2.2", ""},
		{"v1", "1.0.0", ""},
		{"v1.0.0+a", "v1.0.0+b", ""},
		{"dev", "v0.2.2", "switch"},
		{"v0.2.2", "custom-build", "switch"},
		{"custom-build", "custom-build", ""},
	} {
		if got := centerReleaseAction(tt.running, tt.target); got != tt.want {
			t.Errorf("%s → %s: got %q, want %q", tt.running, tt.target, got, tt.want)
		}
	}
}
