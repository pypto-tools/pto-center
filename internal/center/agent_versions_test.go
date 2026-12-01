package center

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestAgentTargetRecheckedWhenIdentityOrPlatformChanges(t *testing.T) {
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	name, key := "canary", Token()
	invite, err := s.Invite(name, "CI")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Enroll(name, invite, key); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	tool := p.Tool{Digest: p.Hash([]byte("fixture")), Version: "v2", Platforms: []string{"linux/amd64"},
		Manifest: p.Manifest{ID: p.AgentTool, Capabilities: []string{"probe", "update", "rollback"}}}
	if err := registerBundle(tx, []byte("{}"), tool); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	in := Selection{Bundle: tool.Digest, Action: "update", Nodes: []string{name}}
	x86 := p.AgentInventory("v1", "linux/amd64", true)
	arm := p.AgentInventory("v1", "linux/arm64", true)
	if err := s.recordAgentConnection(name, key, &arm); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Preview("admin", false, in); !errors.Is(err, errTaskTarget) {
		t.Fatal("wrong platform in preview", err)
	}
	if err := s.recordAgentConnection(name, key, &x86); err != nil {
		t.Fatal(err)
	}
	plan, err := s.Preview("admin", false, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.recordAgentConnection(name, key, &arm); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish("admin", plan.ID); !errors.Is(err, errTaskTarget) {
		t.Fatal("platform changed after preview", err)
	}
	if err := s.recordAgentConnection(name, key, &x86); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish("admin", plan.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.recordAgentConnection(name, Token(), nil); err == nil {
		t.Fatal("invalid credential cleared inventory")
	}
	if err := s.recordAgentConnection(name, key, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.next(context.Background(), name); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("legacy worker got an Agent binary", err)
	}
	state, err := s.State()
	if err != nil || len(state.Tasks) != 1 || state.Tasks[0].State != "failed" || len(state.Inventory) != 0 {
		t.Fatal(state, err)
	}
	versions, err := s.agentVersions(name)
	if err != nil || len(versions) != 4 {
		t.Fatal("history was lost", versions, err)
	}
}

func TestAgentDirectionAcrossSelectionAndDispatch(t *testing.T) {
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	keys := map[string]string{}
	report := func(node, version string) {
		t.Helper()
		inv := p.AgentInventory(version, "linux/arm64", true)
		if err := s.recordAgentConnection(node, keys[node], &inv); err != nil {
			t.Fatal(err)
		}
	}
	for node, version := range map[string]string{"older": "v0.2.2", "newer": "v0.3.0"} {
		keys[node] = Token()
		invite, err := s.Invite(node, node)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Enroll(node, invite, keys[node]); err != nil {
			t.Fatal(err)
		}
		report(node, version)
	}
	release := p.Tool{Version: "v0.2.10", Digest: p.Hash([]byte("arm64 agent")), Platforms: []string{"linux/arm64"},
		Manifest: p.Manifest{ID: p.AgentTool, Capabilities: []string{"probe", "update", "rollback"}}}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := registerBundle(tx, []byte("{}"), release); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	in := Selection{Bundle: release.Digest, Action: "update", Nodes: []string{"older", "newer"}}
	if _, err = s.Preview("admin", false, in); !errors.Is(err, errTaskTarget) || !strings.Contains(err.Error(), "回退") {
		t.Fatal("mixed directions", err)
	}
	round, err := s.preview("admin", false, Selection{}, &RolloutRequest{Bundle: release.Digest, First: "older", Next: "newer"})
	if err != nil || len(round.Tasks) != 1 || round.Tasks[0].Node != "older" {
		t.Fatal("rollout included a downgrade", round.Tasks, err)
	}
	in.Nodes = []string{"older"}
	plan, err := s.Preview("admin", false, in)
	if err != nil {
		t.Fatal(err)
	}
	report("older", "v0.3.0")
	if _, err = s.Publish("admin", plan.ID); !errors.Is(err, errTaskTarget) {
		t.Fatal("accepted stale preview", err)
	}
	report("older", "v0.2.2")
	if _, err = s.Publish("admin", plan.ID); err != nil {
		t.Fatal(err)
	}
	report("older", "v0.3.0")
	if _, err = s.next(context.Background(), "older"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("dispatched stale update", err)
	}
	state, err := s.State()
	if err != nil || len(state.Tasks) != 1 || state.Tasks[0].State != "failed" {
		t.Fatal(state.Tasks, err)
	}
	// The node can upgrade its Agent over NetBird to gain proxy support.
	if err := s.setUpdateProxy("older", "", "http://127.0.0.1:7890", 1); err != nil {
		t.Fatal(err)
	}
	report("older", "v0.2.2")
	plan, err = s.Preview("admin", false, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish("admin", plan.ID); err != nil {
		t.Fatal(err)
	}
	if task, err := s.nextForAgent(context.Background(), "older", dispatchPeer{publishers: true}); err != nil || task.ID != plan.Tasks[0].ID || task.UpdateProxy != "" {
		t.Fatal(task, err)
	}
}
