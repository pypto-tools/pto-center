package tests_test

import (
	"archive/zip"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/pypto-tools/pto-center/internal/center"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

// Run only in a fresh disposable VM. This exercises the installed system units,
// the real socket-activated root process and the unprivileged Agent and payload.
func TestNodeExecutorOnSystemd(t *testing.T) {
	bin := os.Getenv("PTO_DISPOSABLE_SYSTEMD_BIN")
	if bin == "" {
		t.Skip("requires an explicitly selected disposable systemd VM")
	}
	if os.Geteuid() != 0 || !filepath.IsAbs(bin) {
		t.Fatal("requires root and an absolute build directory in the disposable VM")
	}
	expectedVersion := os.Getenv("AGENT_VERSION")
	if !p.Version.MatchString(expectedVersion) {
		t.Fatal("set AGENT_VERSION to the version used by make build")
	}
	const maintenanceUnit = "/etc/systemd/system/pto-maint-demo-managed-custom.restart@.service"
	const proxyDropin = "pto-maint-.service.d/80-pto-update-proxy.conf"
	updateUnits := []string{"pto-executor-update.socket", "pto-executor-update.path", "pto-executor-update.service"}
	for _, name := range updateUnits {
		if _, err := os.Lstat(filepath.Join("/etc/systemd/system", name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("requires an unused unit: %s", name)
		}
	}
	for _, path := range []string{"/home/pypto-tools/pto-agent", "/opt/pto-managed", "/var/lib/pto-executor", "/run/pto-executor.sock",
		"/run/pto-executor-update.sock", maintenanceUnit, "/etc/systemd/system/" + proxyDropin,
		"/etc/systemd/system/pto-agent.service", "/etc/systemd/system/pto-executor.service", "/etc/systemd/system/pto-executor.socket", "/etc/systemd/system/pto-managed@.service"} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("requires an unused path: %s", path)
		}
	}
	l := newLab(t)
	const node = "systemd-test"
	const unit = "pto-managed@demo-managed.service"
	manager := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("systemctl", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("systemctl %v: %s (%v)", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := exec.Command("journalctl", "--no-pager", "-n", "80", "-u", "pto-agent", "-u", "pto-executor", "-u", "pto-executor-update", "-u", unit).CombinedOutput()
			t.Logf("systemd: %s", out)
		}
		// All files and accounts belong to the disposable VM. Stop its test
		// services before closing the ephemeral Center and dropping its identity.
		for _, name := range []string{"pto-agent.service", unit, "pto-executor-update.path", "pto-executor-update.socket", "pto-executor-update.service", "pto-executor.socket", "pto-executor.service"} {
			exec.Command("systemctl", "stop", name).Run()
		}
	})
	read := func(path string) []byte {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	repo := filepath.Dir(bin)
	assets := map[string][]byte{"__main__.py": read(filepath.Join(repo, "deploy/install-agent.py")), "executor-units.json": []byte("{}"),
		"center-ca.pem":               pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: l.nodes.Certificate().Raw}),
		"release.pub":                 []byte(base64.StdEncoding.EncodeToString(l.priv.Public().(ed25519.PublicKey))),
		"pto-agent-" + runtime.GOARCH: read(filepath.Join(bin, "pto-agent")), "pto-executor-" + runtime.GOARCH: read(filepath.Join(bin, "pto-executor"))}
	for _, name := range append([]string{"pto-agent.service", "pto-executor.service", "pto-executor.socket", "pto-managed@.service"}, updateUnits...) {
		assets[name] = read(filepath.Join(repo, "deploy", name))
	}
	assets[filepath.Base(proxyDropin)] = read(filepath.Join(repo, "deploy", proxyDropin))
	digests := map[string]string{}
	for name, data := range assets {
		digests[name] = p.Hash(data)
	}
	assets["profile.json"], _ = json.Marshal(map[string]any{"version": expectedVersion, "center": l.nodes.URL, "sha256": digests})
	dir := t.TempDir()
	installer := filepath.Join(dir, "install.pyz")
	file, err := os.Create(installer)
	if err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(file)
	for name, data := range assets {
		entry, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = entry.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err = archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	invite, err := l.store.Invite(node, "CI")
	if err != nil {
		t.Fatal(err)
	}
	invitePath := filepath.Join(dir, "invite")
	if err = os.WriteFile(invitePath, []byte(invite), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("python3", installer, "--node", node, "--invite-file", invitePath).CombinedOutput(); err != nil {
		t.Fatalf("install: %s (%v)", out, err)
	}
	l.until(func(s center.State) bool {
		for _, o := range s.Inventory {
			if o.Node == node && o.Tool == p.AgentTool {
				return o.Executor && o.ExecutorManaged && o.ExecutorVersion == expectedVersion && o.Running == expectedVersion
			}
		}
		return false
	})
	fixture := filepath.Join(repo, "examples/managed-service")
	var schema p.Values
	if err = json.Unmarshal(read(filepath.Join(fixture, "config.schema.json")), &schema); err != nil {
		t.Fatal(err)
	}
	manifest := read(filepath.Join(fixture, "pto-tool.json"))
	register := func(version string) p.Tool {
		t.Helper()
		r := p.Release{Manifest: manifest, Version: version, Schema: schema, Adapter: read(filepath.Join(fixture, "adapter.py")), Payload: read(filepath.Join(fixture, "service"))}
		raw, _ := json.Marshal(r)
		var tool p.Tool
		if l.request("admin", "POST", "/api/register", p.Bundle{Release: r, Signature: ed25519.Sign(l.priv, raw)}, &tool) != 201 {
			t.Fatal("register", version)
		}
		return tool
	}
	v1, v2 := register("v1"), register("v2")
	for action := range v1.Manifest.SystemActions {
		grant := map[string]any{"bundle": v1.Digest, "action": action, "expectedGroups": []string{}, "groups": []string{"CI"}}
		if l.request("admin", "POST", "/api/executor-grants", grant, nil) != 200 {
			t.Fatal("grant", action)
		}
	}
	nodes := []string{node}
	l.run(v1, "install", nodes, nil, nil, "succeeded")
	effectiveUID := func(unit string) int {
		pid := manager("show", "--property=MainPID", "--value", unit)
		for _, line := range strings.Split(string(read(filepath.Join("/proc", pid, "status"))), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 5 && fields[0] == "Uid:" {
				uid, err := strconv.Atoi(fields[2])
				if err != nil {
					t.Fatal(err)
				}
				return uid
			}
		}
		t.Fatalf("effective UID missing for %s", unit)
		return -1
	}
	if effectiveUID("pto-executor.service") != 0 || effectiveUID("pto-agent.service") == 0 || effectiveUID(unit) == 0 {
		t.Fatal("incorrect service identities")
	}
	l.run(v1, "apply-config", nodes, p.Values{"workers": 3}, nil, "succeeded")
	id := func() string { return manager("show", "--property=InvocationID", "--value", unit) }
	previous := id()
	l.run(v1, "custom.restart", nodes, nil, nil, "succeeded")
	if current := id(); current == "" || current == previous {
		t.Fatal("service was not restarted")
	}
	l.run(v2, "update", nodes, nil, nil, "succeeded")
	l.run(v1, "rollback", nodes, nil, nil, "succeeded")

	// Use the installed prefix drop-in and a real template instance. An
	// ordinary systemctl start does not inherit the calling executor's env.
	const proxy = "http://127.0.0.1:7890"
	unitText := "[Service]\nType=oneshot\n"
	for _, name := range []string{"http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY"} {
		unitText += "ExecStart=/usr/bin/test ${" + name + "} = " + proxy + "\n"
	}
	if err := os.WriteFile(maintenanceUnit, []byte(unitText), 0644); err != nil {
		t.Fatal(err)
	}
	manager("daemon-reload")
	m := v1.Manifest
	m.SystemActions["custom.restart"] = "native-maintenance"
	manifest, err = json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	native := register("v3")
	grant := map[string]any{"bundle": native.Digest, "action": "custom.restart", "expectedGroups": []string{}, "groups": []string{"CI"}}
	if code := l.request("admin", "POST", "/api/executor-grants", grant, nil); code != 200 {
		t.Fatal(code)
	}
	if code := l.request("admin", "POST", "/api/node-update-proxy", map[string]string{"name": node, "expected": "", "proxy": proxy}, nil); code != 204 {
		t.Fatal(code)
	}
	l.run(native, "custom.restart", nodes, nil, nil, "succeeded")

	// Drive the independent root updater via the same signed task and real
	// socket-activated processes used by the web console.
	units := executorUnits(t, filepath.Join(repo, "deploy"))
	base := "/home/pypto-tools/pto-agent"
	original := assets["pto-executor-"+runtime.GOARCH]
	old := l.executorRelease(expectedVersion, original, units)
	candidate := read(os.Getenv("PTO_EXECUTOR_CANDIDATE"))
	units["pto-executor.service"] = append(units["pto-executor.service"], []byte("\n# candidate unit\n")...)
	newer := l.executorRelease("v0.0.1-systemd-test", candidate, units)
	wrong := l.executorRelease("v0.0.2-systemd-test", candidate, units)
	agentInvocation := manager("show", "--property=InvocationID", "--value", "pto-agent.service")
	l.run(newer, "update", nodes, nil, nil, "succeeded")
	if effectiveUID("pto-executor-update.service") != 0 || p.Hash(read("/etc/systemd/system/pto-executor.service")) != p.Hash(units["pto-executor.service"]) {
		t.Fatal("independent updater failed to activate the signed unit")
	}
	result := l.run(wrong, "update", nodes, nil, nil, "failed")
	if !strings.Contains(result[0].Result.Summary, "已恢复 "+newer.Version) {
		t.Fatal("missing automatic rollback receipt", result[0].Result)
	}
	l.run(old, "rollback", nodes, nil, nil, "succeeded")
	l.run(old, "probe", nodes, nil, nil, "succeeded")
	if manager("is-active", "pto-executor.socket") != "active" || p.Hash(read(filepath.Join(base, "app/pto-executor"))) != p.Hash(original) ||
		p.Hash(read(filepath.Join(base, "app/pto-executor-updater"))) != p.Hash(original) ||
		p.Hash(read("/etc/systemd/system/pto-executor.service")) != p.Hash(assets["pto-executor.service"]) ||
		agentInvocation != manager("show", "--property=InvocationID", "--value", "pto-agent.service") {
		t.Fatal("rollback did not restore the executor and preserve the Agent and bootstrap")
	}

	// Re-enroll through the installed Agent unit after another independent
	// executor upgrade. No single original installer contains these two versions.
	l.run(newer, "update", nodes, nil, nil, "succeeded")
	manager("stop", "pto-agent.service")
	if code := l.request("admin", "POST", "/api/delete-node", map[string]any{"name": node, "registration": 1}, nil); code != 204 {
		t.Fatal("remove the old registration", code)
	}
	invite, err = l.store.Invite(node, "CI")
	if err != nil {
		t.Fatal(err)
	}
	credential := filepath.Join(base, "state/credential")
	receipt := filepath.Join(base, "config/enrolled.sha256")
	oldKey := read(credential)
	if string(read(receipt)) != p.Hash(oldKey) {
		t.Fatal("initial installer receipt does not match the original credential")
	}
	for _, path := range []string{credential, receipt} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(invitePath, []byte(invite), 0600); err != nil {
		t.Fatal(err)
	}
	unitInvite := filepath.Join(base, "config/invite")
	if out, err := exec.Command("install", "-o", "root", "-g", "pto-agent", "-m", "0640", invitePath, unitInvite).CombinedOutput(); err != nil {
		t.Fatalf("place the new invitation: %s (%v)", out, err)
	}
	reconnected := func(s center.State) bool {
		if len(s.Nodes) != 1 || s.Nodes[0].Registration != 2 || !s.Nodes[0].Online {
			return false
		}
		for _, o := range s.Inventory {
			if o.Node == node && o.Tool == p.AgentTool {
				return o.Running == expectedVersion && o.ExecutorManaged && o.ExecutorVersion == newer.Version
			}
		}
		return false
	}
	manager("start", "pto-agent.service")
	l.until(reconnected)
	key := read(credential)
	if p.Hash(key) == p.Hash(oldKey) || !p.Digest.Match(key) {
		t.Fatal("Agent did not generate a new credential")
	}
	digest, err := exec.Command("runuser", "-u", "pto-agent", "--", "sha256sum", "--", credential).Output()
	if err != nil || len(strings.Fields(string(digest))) != 2 || strings.Fields(string(digest))[0] != p.Hash(key) {
		t.Fatal("read new credential fingerprint as the Agent user", err)
	}
	if err := os.WriteFile(receipt, []byte(p.Hash(key)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(unitInvite); err != nil {
		t.Fatal(err)
	}
	manager("stop", "pto-agent.service")
	l.until(func(s center.State) bool { return len(s.Nodes) == 1 && !s.Nodes[0].Online })
	manager("start", "pto-agent.service")
	l.until(reconnected)
	if string(read(receipt)) != p.Hash(read(credential)) || p.Hash(read(filepath.Join(base, "app/pto-executor"))) != p.Hash(candidate) ||
		p.Hash(read(filepath.Join(base, "app/pto-executor-updater"))) != p.Hash(original) {
		t.Fatal("re-enrollment changed the credential receipt, executor, or bootstrap")
	}
}
