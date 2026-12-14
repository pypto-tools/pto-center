package center

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

type adoptionFixture struct {
	*Store
	dir  string
	pub  ed25519.PublicKey
	tool p.Tool
	inv  p.Inventory
}

func setupAdoption(t *testing.T, nodes ...string) *adoptionFixture {
	t.Helper()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	f := &adoptionFixture{dir: t.TempDir(), pub: pub}
	var err error
	f.Store, err = Open(f.dir, pub)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	release := p.Release{Manifest: json.RawMessage(`{
		"apiVersion":"pto-center/v1","id":"tmux","source":{"type":"git","repository":"org/tools"},
		"adapter":"adapter","capabilities":["probe","update"],"maintenanceProgram":"maintenance",
		"actions":[{"id":"custom.adopt-check","title":"check","effect":"read","supportsBatch":true},
			{"id":"custom.adopt","title":"adopt","effect":"change","supportsBatch":true}],
		"systemActions":{"custom.adopt":"signed-maintenance"}}`),
		Adapter: []byte("probe"), MaintenanceProgram: []byte("maintenance"), Version: "v3.8.0"}
	raw, _ := json.Marshal(release)
	bundle, _ := json.Marshal(p.Bundle{Release: release, Signature: ed25519.Sign(key, raw)})
	if f.tool, err = f.Register(bundle); err != nil {
		t.Fatal(err)
	}
	f.inv = p.Inventory{Presence: "present", Installed: "v3.3.1", Running: "v3.3.1", Capabilities: []string{"probe", p.AdoptCheck, p.Adopt},
		Management:   &p.Management{State: "migrate", Provider: "RPM", Entry: "/usr/bin/tmux", Identity: "tmux-3.3a-2.aarch64", Digest: Token(), Destination: "/usr/local/bin/tmux"},
		IdleBlockers: map[string]string{p.Adopt: "2 个服务端"}}
	for _, node := range nodes {
		invite, err := f.Invite(node, "CI")
		if err != nil {
			t.Fatal(err)
		}
		credential := Token()
		if err = f.Enroll(node, invite, credential); err != nil {
			t.Fatal(err)
		}
		agent := p.AgentInventory("v1.0.0", "linux/arm64", true)
		agent.Executor, agent.SignedMaintenance = true, true
		agent.AdoptionReady = true
		if err = f.recordAgentConnection(node, credential, &agent); err != nil {
			t.Fatal(err)
		}
		probe, err := f.next(context.Background(), node)
		if err != nil || probe.Action != "probe" {
			t.Fatalf("probe %+v: %v", probe, err)
		}
		if err = f.finish(probe, p.Reply{ID: probe.ID, Result: p.Result{Status: "succeeded"}, Inventory: &f.inv}); err != nil {
			t.Fatal(err)
		}
	}
	for _, program := range []bool{false, true} {
		_, err = f.executorGroups(grantChange{Bundle: f.tool.Digest, MaintenanceDigest: f.tool.MaintenanceDigest, Action: p.Adopt, Expected: []string{}, Groups: []string{"CI"}}, true, program)
		if err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *adoptionFixture) dispatch(t *testing.T, nodes ...string) []p.Task {
	t.Helper()
	sel := Selection{Bundle: f.tool.Digest, Action: p.Adopt, Nodes: nodes}
	if _, err := f.Preview("viewer", true, sel); err == nil {
		t.Fatal("viewer approved adoption")
	}
	plan, err := f.Preview("admin", false, sel)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Publish("admin", plan.ID); err != nil {
		t.Fatal(err)
	}
	tasks := []p.Task{}
	for _, node := range nodes {
		task, err := f.next(context.Background(), node)
		if err != nil || !task.Adoption.Matches(&f.inv) || !task.RequiresExecutor {
			t.Fatalf("dispatch %+v: %v", task, err)
		}
		tasks = append(tasks, task)
	}
	return tasks
}

func (f *adoptionFixture) wait(t *testing.T, task p.Task) {
	t.Helper()
	w := p.Reply{ID: task.ID, Result: p.Result{Status: p.WaitingIdle, Summary: "active tmux", RetryAt: 1}, Inventory: &f.inv}
	before := time.Now().Unix()
	if err := f.finish(task, w); err != nil {
		t.Fatal(err)
	}
	var retry int64
	if err := f.db.QueryRow(`SELECT json_extract(CAST(result AS TEXT),'$.retryAt') FROM tasks WHERE id=? AND state='waiting-idle'`, task.ID).Scan(&retry); err != nil || retry < before+60 || retry > time.Now().Unix()+60 {
		t.Fatalf("Center should set recheck time: %d, %v", retry, err)
	}
}

func (f *adoptionFixture) makeDue(t *testing.T) {
	t.Helper()
	if _, err := f.db.Exec(`UPDATE tasks SET result=json_set(CAST(result AS TEXT),'$.retryAt',0) WHERE state='waiting-idle'`); err != nil {
		t.Fatal(err)
	}
}

func (f *adoptionFixture) assertState(t *testing.T, id, want string) {
	t.Helper()
	var got string
	if err := f.db.QueryRow("SELECT state FROM tasks WHERE id=?", id).Scan(&got); err != nil || got != want {
		t.Fatalf("state %q, want %q: %v", got, want, err)
	}
}

func TestAdoptionRetryOrderAndReadback(t *testing.T) {
	f := setupAdoption(t, "busy", "idle")
	tasks := f.dispatch(t, "busy", "idle")
	busy, idle := tasks[0], tasks[1]
	f.wait(t, busy)
	if _, err := f.Preview("admin", false, Selection{Bundle: f.tool.Digest, Action: p.Adopt, Nodes: []string{"busy"}}); err == nil {
		t.Fatal("second adoption approved for a waiting target")
	}
	// A success without evidence must never appear as a completed adoption.
	if err := f.finish(idle, p.Reply{ID: idle.ID, Result: p.Result{Status: "succeeded"}, Inventory: &f.inv}); err != nil {
		t.Fatal(err)
	}
	f.assertState(t, idle.ID, "unknown")
	ctx := context.Background()
	tx, err := f.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	later := newTask("busy", f.tool, "update")
	other := p.Task{ID: Token(), Tool: "other", Node: "busy", Action: "custom.test"}
	check := newTask("busy", f.tool, p.AdoptCheck)
	for _, task := range []p.Task{later, other, check} {
		if err := enqueue(tx, task, "admin"); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if f.Store, err = Open(f.dir, f.pub); err != nil {
		t.Fatal(err)
	}
	dispatch := func(want p.Task) {
		t.Helper()
		got, err := f.next(ctx, "busy")
		if err != nil || got.Fingerprint() != want.Fingerprint() {
			t.Fatalf("want %s, got %+v: %v", want.ID, got, err)
		}
	}
	dispatch(other)
	if err = f.finish(other, p.Reply{ID: other.ID, Result: p.Result{Status: "succeeded"}}); err != nil {
		t.Fatal(err)
	}
	dispatch(check)
	f.makeDue(t)
	dispatch(check) // A reconnect replays the outstanding read ahead of a due wait.
	f.inv.IdleBlockers = nil
	if err = f.finish(check, p.Reply{ID: check.ID, Result: p.Result{Status: "succeeded"}, Inventory: &f.inv}); err != nil {
		t.Fatal(err)
	}
	dispatch(busy)
	if err = f.cancelWait(busy.ID); err == nil {
		t.Fatal("cancelled an in-flight operation")
	}
	after := p.Inventory{Presence: "present", Installed: busy.Version, Running: busy.Version, Management: &p.Management{State: "managed", Entry: busy.Adoption.Destination}}
	if err = f.finish(busy, p.Reply{ID: busy.ID, Result: p.Result{Status: "succeeded"}, Inventory: &after}); err != nil {
		t.Fatal(err)
	}
	f.assertState(t, busy.ID, "succeeded")
	dispatch(later)
}

func TestAdoptionWaitRechecksSourceAuthorizationAndCompatibility(t *testing.T) {
	f := setupAdoption(t, "changed", "revoked", "old", "removed", "denied")
	actions := f.dispatch(t, "changed", "revoked", "old", "removed", "denied")
	for _, task := range actions {
		f.wait(t, task)
	}
	if _, err := f.db.Exec(`UPDATE inventory SET raw=json_set(CAST(raw AS TEXT),'$.management.digest','changed') WHERE node='changed' AND tool='tmux'`); err != nil {
		t.Fatal(err)
	}
	if err := f.SetGroups("revoked", []string{"CI"}, []string{"User"}); err != nil {
		t.Fatal(err)
	}
	if err := f.Revoke("removed"); err != nil {
		t.Fatal(err)
	}
	f.makeDue(t)
	for _, task := range actions {
		if task.Node == "denied" {
			if _, err := f.executorGroups(grantChange{Bundle: f.tool.Digest, MaintenanceDigest: f.tool.MaintenanceDigest, Expected: []string{"CI"}, Groups: []string{}}, true, true); err != nil {
				t.Fatal(err)
			}
		}
		_, err := f.nextForAgent(context.Background(), task.Node, dispatchPeer{publishers: true, signedBundles: true, idleWait: task.Node != "old"})
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("%s: dispatch despite changed conditions: %v", task.Node, err)
		}
		if task.Node == "removed" {
			f.assertState(t, task.ID, "superseded")
		} else {
			f.assertState(t, task.ID, "failed")
		}
	}
}

func TestCancelIdleWaitOnlyAsAdministrator(t *testing.T) {
	f := setupAdoption(t, "node")
	task := f.dispatch(t, "node")[0]
	s := New(f.Store, "adminpw", "viewerpw")
	call := func(user string, code int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "https://center.example/api/cancel-wait", strings.NewReader(`{"taskId":"`+task.ID+`"}`))
		r.SetBasicAuth(user, user+"pw")
		r.Header.Set("X-PTO-Request", "1")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.AdminHandler().ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("got %d want %d: %s", w.Code, code, w.Body)
		}
	}
	call("admin", 409)
	f.wait(t, task)
	call("viewer", 403)
	f.assertState(t, task.ID, p.WaitingIdle)
	call("admin", 200)
	call("admin", 200)
	f.assertState(t, task.ID, "cancelled")
	f.makeDue(t)
	if _, err := f.next(context.Background(), "node"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cancelled task dispatched: %v", err)
	}
}

func TestIdleWaitRetainsProxyAndRejectsReadDeferral(t *testing.T) {
	f := setupAdoption(t, "node")
	const first = "http://127.0.0.1:7890"
	if err := f.setUpdateProxy("node", "", first, 1); err != nil {
		t.Fatal(err)
	}
	task := f.dispatch(t, "node")[0]
	f.wait(t, task)
	if err := f.setUpdateProxy("node", first, "http://127.0.0.1:7892", 1); err != nil {
		t.Fatal(err)
	}
	check, err := f.Preview("viewer", true, Selection{Bundle: f.tool.Digest, Action: p.AdoptCheck, Nodes: []string{"node"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Publish("viewer", check.ID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	read, err := f.next(ctx, "node")
	if err != nil || read.Action != p.AdoptCheck || read.UpdateProxy != "http://127.0.0.1:7892" {
		t.Fatalf("unexpected read dispatch %+v: %v", read, err)
	}
	if err = f.finish(read, p.Reply{ID: read.ID, Result: p.Result{Status: p.WaitingIdle, Summary: "busy"}}); err == nil {
		t.Fatal("read-only task deferred")
	}
	if err = f.finish(read, p.Reply{ID: read.ID, Result: p.Result{Status: "succeeded"}, Inventory: &f.inv}); err != nil {
		t.Fatal(err)
	}
	f.makeDue(t)
	retry, err := f.next(ctx, "node")
	if err != nil || retry.UpdateProxy != first || retry.Fingerprint() != task.Fingerprint() {
		t.Fatalf("proxy or task changed while waiting: %+v %v", retry, err)
	}
}

func TestAdoptionRejectsOutdatedExecutorBeforePublish(t *testing.T) {
	f := setupAdoption(t, "node")
	sel := Selection{Bundle: f.tool.Digest, Action: p.Adopt, Nodes: []string{"node"}}
	plan, err := f.Preview("admin", false, sel)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.Exec(`UPDATE inventory SET raw=json_remove(CAST(raw AS TEXT),'$.adoptionReady') WHERE node='node' AND tool='pto-agent'`); err != nil {
		t.Fatal(err)
	}
	if _, err = f.Publish("admin", plan.ID); err == nil || !strings.Contains(err.Error(), "升级 Agent") {
		t.Fatalf("missing compatibility check: %v", err)
	}
	if _, err = f.Preview("admin", false, sel); err == nil {
		t.Fatal("new preview accepted the older executor")
	}
}
