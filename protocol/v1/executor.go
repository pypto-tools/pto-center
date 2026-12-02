package protocol

import (
	"encoding/json"
	"time"
)

const ExecutorHeader = "X-PTO-System-Executor"
const WorkerInstanceHeader = "X-PTO-Worker-Instance"
const SignedMaintenance = "signed-maintenance"
const SignedMaintenanceHeader = "X-PTO-Approved-Maintenance"

// Allow the same time as an ordinary installation for package-manager work.
const ExecutorRunLimit = 2 * time.Hour
const ExecutorRecoveryLimit = 5 * time.Minute

// ExecutorTask is delivered directly to the local executor by the authenticated
// Center. A release can declare an operation but cannot grant permission for it.
type ExecutorTask struct {
	Task                      Task           `json:"task"`
	Publisher                 *ToolPublisher `json:"publisher,omitempty"`
	ApprovedMaintenanceDigest string         `json:"approvedMaintenanceDigest,omitempty"`
}

func (t Task) Fingerprint() string {
	raw, _ := json.Marshal(t)
	return Hash(raw)
}
