package protocol

import (
	"slices"
	"strings"
)

const (
	AdoptCheck     = "custom.adopt-check"
	Adopt          = "custom.adopt"
	WaitingIdle    = "waiting-idle"
	IdleWaitHeader = "X-PTO-Idle-Wait"
	AdoptionHeader = "X-PTO-Tool-Adoption"
)

// Management describes the installation observed by the adapter. Identity is
// the exact source package, including release and architecture when applicable.
type Management struct {
	State       string `json:"state"`
	Provider    string `json:"provider,omitempty"`
	Entry       string `json:"entry,omitempty"`
	Identity    string `json:"identity,omitempty"`
	Digest      string `json:"digest,omitempty"`
	Destination string `json:"destination,omitempty"`
	Impact      string `json:"impact,omitempty"`
	Version     string `json:"version,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

func (m *Management) hasTarget() bool {
	return m != nil && (m.State == "adopt" || m.State == "migrate" && strings.TrimSpace(m.Destination) != "")
}

// Bind only the stable source of the proposed change. Process counts and
// other transient evidence can change while the operator reviews a plan.
func (o *Inventory) AdoptionTarget() *Management {
	if o == nil || o.Presence != "present" || o.Installed == "" || !slices.Contains(o.Capabilities, Adopt) {
		return nil
	}
	m := o.Management
	if !m.hasTarget() || m.Provider == "" || m.Entry == "" || m.Identity == "" {
		return nil
	}
	target := *m
	target.Version = o.Installed
	target.Reason = ""
	return &target
}

func (m *Management) Matches(o *Inventory) bool {
	target := o.AdoptionTarget()
	return m != nil && target != nil && *m == *target
}

// In-place adoption pins the original package, even when a more recent
// release carries the adapter. Migration may move to a newer version only.
func (m *Management) Allows(version string) bool {
	return m.hasTarget() && (m.State == "adopt" || m.Version == version || ReleaseDirection(m.Version, version) == "update")
}

func (m *Management) Verified(o *Inventory, version string) bool {
	if !m.hasTarget() || o == nil || o.Presence != "present" || o.Management == nil || o.Management.State != "managed" {
		return false
	}
	if m.State == "adopt" {
		version = m.Version
		if o.Management.Identity != m.Identity || o.Management.Entry != m.Entry || o.Management.Digest != m.Digest {
			return false
		}
	} else if o.Management.Entry != m.Destination {
		return false
	}
	return o.Installed == version && o.Running == version
}

// Existing independent custom actions keep their original semantics.
func (m Manifest) SupportsAdoption() bool {
	check, ok := m.Action(AdoptCheck)
	change, hasChange := m.Action(Adopt)
	return ok && check.Effect == "read" && hasChange && change.Effect == "change" && m.SystemActions[Adopt] == SignedMaintenance
}

// Only a pre-write check may defer a change. Install and configuration have
// separate workflow and baseline semantics and cannot yield the queue.
func (a Action) CanWaitForIdle() bool {
	return a.Effect == "change" && (a.ID == "update" || a.ID == "rollback" || a.ID == "activate" || strings.HasPrefix(a.ID, "custom."))
}
