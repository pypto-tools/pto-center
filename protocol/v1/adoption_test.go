package protocol

import "testing"

func TestAdoptionPinsSourceAndEffectiveVersion(t *testing.T) {
	old := Inventory{Presence: "present", Installed: "v0.75.0", Capabilities: []string{"probe", AdoptCheck, Adopt},
		Management: &Management{State: "adopt", Provider: "RPM", Entry: "/usr/bin/netbird", Identity: "netbird-0.75.0-1.aarch64", Digest: Hash([]byte("vendor"))}}
	target := old.AdoptionTarget()
	if target == nil || target.Version != old.Installed || !target.Allows("v0.84.1") {
		t.Fatal("in-place target missing")
	}
	old.Management.Reason = "transient detail"
	old.IdleBlockers = map[string]string{Adopt: "busy"}
	if !target.Matches(&old) {
		t.Fatal("transient reason changed the source")
	}
	old.Management.Digest = Hash([]byte("changed"))
	if target.Matches(&old) {
		t.Fatal("different package bytes retained approval")
	}
	managed := *target
	managed.State = "managed"
	after := Inventory{Presence: "present", Installed: old.Installed, Running: old.Installed, Management: &managed}
	if !target.Verified(&after, "v0.84.1") {
		t.Fatal("adoption must preserve original vendor version")
	}
	after.Installed, after.Running = "v0.84.1", "v0.84.1"
	if target.Verified(&after, "v0.84.1") {
		t.Fatal("an implicit update passed adoption")
	}
	target.State, target.Destination = "migrate", "/usr/local/bin/netbird"
	if target.Allows("v0.70.0") || !target.Allows("v0.75.0") || !target.Allows("v0.84.1") {
		t.Fatal("migration direction check")
	}
	if target.Verified(&after, "v0.84.1") {
		t.Fatal("unmigrated entry accepted")
	}
	after.Management.Entry = target.Destination
	if !target.Verified(&after, "v0.84.1") {
		t.Fatal("verified migration rejected")
	}
}

func TestAdoptionRequiresMigrationDestination(t *testing.T) {
	for _, destination := range []string{"", "  "} {
		source := Management{State: "migrate", Provider: "RPM", Identity: "tmux-3.3a", Entry: "/usr/bin/tmux", Destination: destination}
		before := Inventory{Presence: "present", Installed: "v3.3.1", Capabilities: []string{Adopt}, Management: &source}
		if before.AdoptionTarget() != nil {
			t.Fatalf("migration with destination %q was eligible for preview", destination)
		}
		// A receipt for a plan saved by an older Center must also fail closed.
		source.Version = before.Installed
		for _, entry := range []string{destination, "/usr/local/bin/tmux"} {
			after := Inventory{Presence: "present", Installed: "v3.8.0", Running: "v3.8.0",
				Management: &Management{State: "managed", Entry: entry}}
			if source.Verified(&after, "v3.8.0") {
				t.Fatalf("destination %q verified with entry %q", destination, entry)
			}
		}
	}
}

func TestOnlyExplicitPreflightCanWait(t *testing.T) {
	if Final(WaitingIdle) {
		t.Fatal("a wait must not be terminal")
	}
	for _, id := range []string{"probe", "install", "read-config", "validate-config", "apply-config", AdoptCheck} {
		effect := "change"
		if id == AdoptCheck {
			effect = "read"
		}
		if (Action{ID: id, Effect: effect}).CanWaitForIdle() {
			t.Fatal(id)
		}
	}
	for _, id := range []string{"update", "rollback", "activate", Adopt} {
		if !(Action{ID: id, Effect: "change"}).CanWaitForIdle() {
			t.Fatal(id)
		}
	}
	m := Manifest{Actions: []Action{{ID: Adopt, Effect: "change"}}, SystemActions: map[string]string{Adopt: SignedMaintenance}}
	if m.SupportsAdoption() {
		t.Fatal("unrelated custom action acquired the adoption protocol")
	}
	m.Actions = append(m.Actions, Action{ID: AdoptCheck, Effect: "read"})
	if !m.SupportsAdoption() {
		t.Fatal("paired signed actions did not opt in")
	}
}
