package executor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestSignedMaintenanceFailureReceipt(t *testing.T) {
	journal := t.TempDir()
	for _, tc := range []struct{ script, status, summary string }{
		{"exit 23", "failed", "exit status 23"},
		{"exit 75", "failed", "exit status 75"},
		{`echo '{"status":"waiting-idle","summary":"busy"}' > result.json; exit 75`, p.WaitingIdle, "busy"},
		{`echo '{"status":"waiting-idle","summary":"busy"}' > result.json; exit 1`, "failed", "exit status 1"},
		{`echo '{"status":"succeeded","summary":"bad report"}' > result.json; exit 1`, "failed", "exit status 1"},
		{`echo '{"status":"failed","summary":"missing backup"}' > result.json; exit 1`, "failed", "missing backup"},
		{"exec /bin/sleep 60", "unknown", "中断"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		task := p.Task{ID: p.Hash([]byte(tc.script)), Action: "custom.refresh"}
		release := p.Release{MaintenanceProgram: []byte("#!/bin/sh\n" + tc.script + "\n")}
		result := signedMaintenance(ctx, journal, task, release)
		cancel()
		if result.Status != tc.status || !strings.Contains(result.Summary, tc.summary) {
			t.Fatalf("%s: %+v", tc.script, result)
		}
		if _, err := os.Stat(filepath.Join(journal, "requests", task.ID)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("private task directory survived termination", err)
		}
	}
}

func TestSignedMaintenanceWithRelativeJournal(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	journal, err := filepath.Rel(cwd, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	task := p.Task{ID: p.Hash([]byte("relative journal")), Action: "install"}
	script := "#!/bin/sh\n" + `test "$HOME" = "$(pwd)" && test "$0" = "$HOME/maintenance" && test -r "$HOME/task.json"`
	result := signedMaintenance(context.Background(), journal, task, p.Release{MaintenanceProgram: []byte(script)})
	if result.Status != "succeeded" {
		t.Fatalf("relative journal %q: %+v", journal, result)
	}
}

func TestSignedMaintenanceRetriesBusyExecutableBeforeStart(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "maintenance")
	if err := os.WriteFile(program, []byte("#!/bin/sh\necho started >> executions\nexit 26\n"), 0700); err != nil {
		t.Fatal(err)
	}
	hold, err := os.OpenFile(program, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	if _, err = startMaintenanceProgram(context.Background(), program, ""); !errors.Is(err, syscall.ETXTBSY) {
		t.Fatalf("permanently busy executable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err = startMaintenanceProgram(ctx, program, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancellation during retry: %v", err)
	}

	time.AfterFunc(40*time.Millisecond, func() { hold.Close() })
	cmd, err := startMaintenanceProgram(context.Background(), program, "")
	if err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err = cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 26 {
		t.Fatalf("maintenance exit status: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "executions")); err != nil || string(data) != "started\n" {
		t.Fatalf("maintenance executions: %q, %v", data, err)
	}
}

func TestManagedDeploymentRecovery(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dir := filepath.Join(root, "demo")
	failing := "enable"
	remainingSamples := 0
	var calls []string
	host := Host{Directory: root, Systemctl: func(ctx context.Context, args ...string) error {
		calls = append(calls, args[0])
		if args[0] == "is-active" && remainingSamples > 0 {
			remainingSamples--
			if remainingSamples == 0 {
				return errors.New("service exited during startup")
			}
		}
		if args[0] == failing {
			failing = ""
			return errors.New("unit failed")
		}
		return ctx.Err()
	}}
	schema := p.Values{"type": "object", "additionalProperties": false, "required": []string{"workers"},
		"properties": p.Values{"workers": p.Values{"type": "integer", "minimum": 1}}, "default": p.Values{"workers": 2}}
	release := p.Release{Schema: schema, Payload: []byte("one")}
	task := p.Task{Tool: "demo", Version: "v1", Bundle: p.Hash(release.Payload), Action: "install"}
	attempt := 0
	expect := func(op string, want string) {
		t.Helper()
		attempt++
		task.ID = p.Hash([]byte(strconv.Itoa(attempt)))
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
	remainingSamples = 2
	expect("deploy", "failed")
	if active, err := activeRelease(dir); err != nil || active != "releases/"+original {
		t.Fatalf("unstable process left active: %q %v", active, err)
	}
	release.Payload = []byte("incompatible")
	task.Bundle = p.Hash(release.Payload)
	schema["properties"].(p.Values)["workers"].(p.Values)["minimum"] = 3
	calls = nil
	expect("deploy", "failed")
	if len(calls) != 0 {
		t.Fatalf("incompatible config reached systemd: %v", calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "releases", task.Bundle)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged incompatible release: %v", err)
	}
	schema["properties"].(p.Values)["workers"].(p.Values)["minimum"] = 1
	task.Action, task.SchemaVersion = "apply-config", 1
	task.Expected, task.Values = p.Values{"workers": 2}, p.Values{"workers": 4}
	expect("configure", "conflict") // ordinary config for v2 cannot reach the installed v1
	task.Version, task.Expected = "v1", p.Values{"workers": 7}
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
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.IsAbs() || r.URL.Host != "127.0.0.1:1" || r.URL.Path != "/maintenance" {
			t.Errorf("unexpected maintenance download: %s", r.URL)
		}
		w.Write([]byte("signed-version"))
	}))
	defer proxy.Close()
	task.UpdateProxy = p.UpdateProxy(proxy.URL)
	if res := host.maintenance(context.Background(), root, task, release); res.Status != "failed" || starts != 1 {
		t.Fatal("missing proxy drop-in must block the start", res)
	}
	file := filepath.Join(request, "update-proxy.env")
	host.CheckProxyFile = func(_ context.Context, got, path string) error {
		if got != unit || path != file {
			t.Fatalf("unexpected proxy scope: %s %s", got, path)
		}
		return nil
	}
	host.Systemctl = func(ctx context.Context, args ...string) error {
		st, err := os.Stat(file)
		if err != nil || st.Mode().Perm() != 0400 {
			t.Fatalf("proxy file: %v %v", st, err)
		}
		raw, err := os.ReadFile(file)
		if err != nil || string(raw) != strings.Join(task.UpdateProxy.Environment(), "\n")+"\n" {
			t.Fatalf("proxy variables: %s %v", raw, err)
		}
		// Run the same HTTP client as the external tool maintainer with only
		// the environment lines its systemd instance is configured to load.
		cmd := exec.CommandContext(ctx, "/usr/bin/python3", "-c", `import urllib.request
with urllib.request.urlopen("http://127.0.0.1:1/maintenance", timeout=3) as response:
    assert response.read() == b"signed-version"`)
		cmd.Env = strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		return cmd.Run()
	}
	if res := host.maintenance(context.Background(), root, task, release); res.Status != "succeeded" {
		t.Fatal(res)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("proxy file left: %v", err)
	}
}

func TestReleaseCleanupPreservesRollbackAndUncertainOperations(t *testing.T) {
	dir, journal := t.TempDir(), t.TempDir()
	releases := filepath.Join(dir, "releases")
	if err := os.Mkdir(releases, 0755); err != nil {
		t.Fatal(err)
	}
	digest := func(name string) string { return p.Hash([]byte(name)) }
	for _, name := range []string{"active", "previous", "uncertain-old", "uncertain-new", "rejected"} {
		if err := os.Mkdir(filepath.Join(releases, digest(name)), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := switchRelease(dir, "releases/"+digest("active")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "previous"), []byte(digest("previous")), 0600); err != nil {
		t.Fatal(err)
	}
	task := p.Task{ID: digest("one-task"), Bundle: digest("uncertain-new")}
	if err := recordReleasePin(dir, task, "releases/"+digest("uncertain-old")); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"", "unknown", "failed"} {
		r, _ := json.Marshal(receipt{Hash: task.Fingerprint(), Result: p.Result{Status: status}})
		if err := os.WriteFile(filepath.Join(journal, task.ID+".json"), r, 0600); err != nil {
			t.Fatal(err)
		}
		if err := pruneReleases(dir, journal); err != nil {
			t.Fatal(err)
		}
		for name, keep := range map[string]bool{"active": true, "previous": true, "uncertain-old": status != "failed", "uncertain-new": status != "failed", "rejected": false} {
			_, err := os.Stat(filepath.Join(releases, digest(name)))
			if keep && err != nil || !keep && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("status %q, release %s: %v, expected keep=%v", status, name, err, keep)
			}
		}
	}
}
