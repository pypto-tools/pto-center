package executor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestManagedDeploymentRecovery(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dir := filepath.Join(root, "demo")
	failing := "enable"
	var calls []string
	host := Host{Directory: root, Systemctl: func(_ context.Context, args ...string) error {
		calls = append(calls, args[0])
		if args[0] == failing {
			failing = ""
			return errors.New("unit failed")
		}
		return nil
	}}
	schema := p.Values{"type": "object", "additionalProperties": false, "required": []string{"workers"},
		"properties": p.Values{"workers": p.Values{"type": "integer", "minimum": 1}}, "default": p.Values{"workers": 2}}
	release := p.Release{Schema: schema, Payload: []byte("one")}
	task := p.Task{Tool: "demo", Version: "v1", Bundle: p.Hash(release.Payload), Action: "install"}
	expect := func(op string, want string) {
		t.Helper()
		if res := host.apply(ctx, task, op, release); res.Status != want {
			t.Fatalf("%s: %+v, want %s", op, res, want)
		}
	}
	expect("deploy", "failed")
	for _, name := range []string{"config.json", "current"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("left %s: %v", name, err)
		}
	}
	expect("deploy", "succeeded")
	original := task.Bundle
	task.Version, task.Action, release.Payload = "v2", "update", []byte("two")
	task.Bundle = p.Hash(release.Payload)
	failing = "restart"
	expect("deploy", "failed")
	if active, err := activeRelease(dir); err != nil || active != "releases/"+original {
		t.Fatalf("rollback: %q %v", active, err)
	}
	schema["properties"].(p.Values)["workers"].(p.Values)["minimum"] = 3
	calls = nil
	expect("deploy", "failed")
	if len(calls) != 0 {
		t.Fatalf("incompatible config reached systemd: %v", calls)
	}
	schema["properties"].(p.Values)["workers"].(p.Values)["minimum"] = 1
	task.Action, task.SchemaVersion = "apply-config", 1
	task.Expected, task.Values = p.Values{"workers": 7}, p.Values{"workers": 4}
	expect("configure", "conflict")
	task.Expected = p.Values{"workers": 2}
	failing = "restart"
	expect("configure", "failed")
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil || string(raw) != `{"workers":2}` {
		t.Fatalf("restored config: %s %v", raw, err)
	}
}

func TestNativeMaintenanceReceivesOnlyCanonicalInputs(t *testing.T) {
	root := t.TempDir()
	task := p.Task{ID: strings.Repeat("a", 64), Tool: "queue", Action: "custom.drain", Params: p.Values{"days": 2}}
	unit := "pto-maint-queue-custom.drain@" + task.ID + ".service"
	request := filepath.Join(root, "requests", task.ID)
	kind := "simple"
	starts := 0
	host := Host{UnitType: func(_ context.Context, got string) (string, error) {
		if got != unit {
			t.Fatalf("lookup %s", got)
		}
		return kind, nil
	}, Systemctl: func(_ context.Context, args ...string) error {
		starts++
		if !slices.Equal(args, []string{"start", unit}) {
			t.Fatalf("args %v", args)
		}
		for _, name := range []string{"task.json", "payload"} {
			st, err := os.Lstat(filepath.Join(request, name))
			if err != nil || st.Mode().Perm() != 0400 {
				t.Fatalf("request %s mode: %v %v", name, st, err)
			}
		}
		raw, err := os.ReadFile(filepath.Join(request, "task.json"))
		var input p.Task
		if err != nil || json.Unmarshal(raw, &input) != nil || task.Fingerprint() != input.Fingerprint() {
			t.Fatalf("task: %s %v", raw, err)
		}
		raw, err = os.ReadFile(filepath.Join(request, "payload"))
		if err != nil || string(raw) != "data" {
			t.Fatalf("payload: %s %v", raw, err)
		}
		return nil
	}}
	release := p.Release{Payload: []byte("data")}
	if res := host.maintenance(context.Background(), root, task, release); res.Status != "failed" || starts != 0 {
		t.Fatal(res)
	}
	kind = "oneshot"
	if res := host.maintenance(context.Background(), root, task, release); res.Status != "succeeded" || starts != 1 {
		t.Fatal(res)
	}
	if _, err := os.Stat(request); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("request left: %v", err)
	}
}
