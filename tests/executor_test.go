package tests_test

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pypto-tools/pto-center/internal/center"
	"github.com/pypto-tools/pto-center/internal/executor"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestNodeRootExecutorLifecycle(t *testing.T) {
	l := newLab(t)
	dir := t.TempDir()
	const name = "ci-executor"
	sock := filepath.Join(t.TempDir(), "x.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "managed")
	home := filepath.Join(root, "demo-managed")
	read := func(path string) []byte {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	fixtures := "../examples/managed-service/"
	// The test service manager records the snapshot loaded at start. The Agent
	// reads it back independently, using the same task protocol as a real unit.
	script := []byte(`#!/usr/bin/python3
import json,sys
from pathlib import Path
h=Path(` + strconv.Quote(home) + `)
t=json.load(sys.stdin)
data={}
if t["action"]=="probe":
    v=h/"current/version"
    data={"presence":"absent"}
    if v.exists():
        live=json.loads((h/"running").read_text())
        data={"presence":"present","installedVersion":v.read_text().strip(),"runningVersion":live["version"]}
        if live["config"]==json.loads((h/"config.json").read_text()): data["activation"]="effective"
elif t["action"]=="read-config":
    data=json.loads((h/"config.json").read_text())
print(json.dumps({"status":"succeeded","data":data}))
`)
	var schema p.Values
	if err = json.Unmarshal(read(fixtures+"config.schema.json"), &schema); err != nil {
		t.Fatal(err)
	}
	register := func(version string) p.Tool {
		r := p.Release{Version: version, Manifest: read(fixtures + "pto-tool.json"), Schema: schema, Adapter: script, Payload: []byte("signed " + version)}
		raw, _ := json.Marshal(r)
		var tool p.Tool
		if l.request("admin", "POST", "/api/register", p.Bundle{Release: r, Signature: ed25519.Sign(l.priv, raw)}, &tool) != 201 {
			t.Fatal("register managed service")
		}
		return tool
	}
	tool := register("v1")
	pool := x509.NewCertPool()
	pool.AddCert(l.nodes.Certificate())
	host := executor.Host{Directory: root, Systemctl: func(ctx context.Context, args ...string) error {
		if args[len(args)-1] != "pto-managed@demo-managed.service" {
			t.Errorf("unexpected unit %v", args)
		}
		if args[0] == "is-active" {
			return nil
		}
		config, err := os.ReadFile(filepath.Join(home, "config.json"))
		if err != nil {
			return err
		}
		version, err := os.ReadFile(filepath.Join(home, "current/version"))
		if err != nil {
			return err
		}
		snapshot, _ := json.Marshal(map[string]any{"config": json.RawMessage(config), "version": strings.TrimSpace(string(version))})
		return os.WriteFile(filepath.Join(home, "running"), snapshot, 0644)
	}}
	handler, err := executor.New(name, l.nodes.URL, &tls.Config{RootCAs: pool}, l.priv.Public().(ed25519.PublicKey), filepath.Join(dir, "ledger"), host)
	if err != nil {
		t.Fatal(err)
	}
	server := http.Server{Handler: handler}
	go server.Serve(ln)
	t.Cleanup(func() { server.Close() })
	l.add(name, tool)
	l.stop(name)
	a := l.agents[name]
	a.ExecutorSocket = sock
	l.agents[name] = a
	l.start(name)
	l.until(func(s center.State) bool {
		for _, o := range s.Inventory {
			if o.Node == name && o.Tool == p.AgentTool {
				return o.Executor
			}
		}
		return false
	})

	grant := func(role, action string, bundle p.Tool, before, after []string, want int) {
		t.Helper()
		in := map[string]any{"bundle": bundle.Digest, "action": action, "expectedGroups": before, "groups": after}
		if got := l.request(role, "POST", "/api/executor-grants", in, nil); got != want {
			t.Fatalf("grant %s: %d, want %d", action, got, want)
		}
	}
	nodes := []string{name}
	empty := []string{}
	groups := []string{"test"}
	grant("viewer", "install", tool, empty, groups, 403)
	grant("admin", "probe", tool, empty, groups, 400)
	selection := center.Selection{Bundle: tool.Digest, Nodes: nodes, Action: "install"}
	code, body := l.requestBody("admin", "POST", "/api/preview", selection)
	if code != http.StatusBadRequest || !strings.Contains(string(body), "所属分组尚未获准执行") {
		t.Fatalf("unapproved root task: HTTP %d, %s", code, body)
	}
	grant("admin", "install", tool, empty, groups, 200)
	grant("admin", "install", tool, empty, []string{"other"}, 409)
	workflow, err := l.store.SaveWorkflow(center.WorkflowDefinition{Name: "节点初始化", Steps: []center.WorkflowStepInput{{Bundle: tool.Digest, Config: p.Values{"workers": 5}}}})
	if err != nil {
		t.Fatal(err)
	}
	start := center.WorkflowStart{RequestID: center.Token(), Workflow: workflow.ID, Revision: workflow.Revision, Nodes: nodes}
	if code := l.request("admin", "POST", "/api/workflow-run", start, nil); code != 400 {
		t.Fatalf("missing config grant: HTTP %d", code)
	}
	rec := l.run(tool, "install", nodes, nil, nil, "succeeded")[0]
	if rec.Result.Phases["verify"].State != "succeeded" || string(read(filepath.Join(home, "current/program"))) != "signed v1" {
		t.Fatal(rec)
	}
	grant("admin", "apply-config", tool, empty, groups, 200)
	if code := l.request("admin", "POST", "/api/workflow-run", start, nil); code != 200 {
		t.Fatalf("workflow: HTTP %d", code)
	}
	run := l.waitWorkflow(start.RequestID, name, "skipped", "succeeded")
	if !run.Receipts[1].Verified || !strings.Contains(string(read(filepath.Join(home, "config.json"))), `"workers":5`) {
		t.Fatal(run)
	}
	l.run(tool, "apply-config", nodes, p.Values{"workers": 3}, nil, "succeeded")
	if !strings.Contains(string(read(filepath.Join(home, "config.json"))), `"workers":3`) {
		t.Fatal("configuration not written")
	}
	grant("admin", "update", tool, empty, groups, 200)
	next := register("v2")
	l.run(next, "apply-config", nodes, p.Values{"workers": 4}, nil, "conflict")
	if !strings.Contains(string(read(filepath.Join(home, "config.json"))), `"workers":3`) {
		t.Fatal("mismatched release changed the installed program's configuration")
	}
	l.run(next, "update", nodes, nil, nil, "succeeded")
	if string(read(filepath.Join(home, "current/program"))) != "signed v2" {
		t.Fatal("incorrect active payload")
	}
	grant("admin", "rollback", tool, empty, groups, 200)
	l.run(tool, "rollback", nodes, nil, nil, "succeeded")
	grant("admin", "custom.restart", tool, empty, groups, 200)
	l.run(tool, "custom.restart", nodes, nil, nil, "succeeded")
	l.stop(name)
	plan := l.preview("admin", tool, "custom.restart", nodes, nil, nil)
	l.publish("admin", plan)
	grant("admin", "custom.restart", tool, groups, empty, 200)
	l.start(name)
	res := l.wait(plan, "failed")[0]
	if !strings.Contains(res.Result.Summary, "尚未获准") {
		t.Fatal(res)
	}
	var granted []string
	if l.request("admin", "GET", "/api/executor-grants?bundle="+tool.Digest+"&action=install", nil, &granted) != 200 || !slices.Equal(groups, granted) {
		t.Fatal(granted)
	}
}

func TestBrowserNodeExecutorGrants(t *testing.T) {
	chrome := os.Getenv("PTO_CHROME")
	if chrome == "" {
		t.Skip("set PTO_CHROME for the grant editor")
	}
	l := newLab(t)
	m := p.Manifest{APIVersion: "pto-center/v1", ID: "worker", Source: p.Source{Type: "git", Repository: "org/worker"},
		Adapter: "adapter", Capabilities: []string{"probe"}, Actions: []p.Action{{ID: "custom.restart", Title: "重启队列", Effect: "change", Batch: true}},
		SystemActions: map[string]string{"custom.restart": "restart-native"}}
	manifest, _ := json.Marshal(m)
	release := p.Release{Manifest: manifest, Version: "v1", Adapter: []byte("fixture")}
	raw, _ := json.Marshal(release)
	var tool p.Tool
	if l.request("admin", "POST", "/api/register", p.Bundle{Release: release, Signature: ed25519.Sign(l.priv, raw)}, &tool) != 201 {
		t.Fatal("register")
	}
	ui := httptest.NewServer(l.svc.AdminHandler())
	defer ui.Close()
	d := startBrowser(t, chrome)
	d.call("Page.navigate", map[string]any{"url": ui.URL + "/#tools"})
	d.submitLogin("admin", "test-admin")
	d.wait(`document.querySelector('#role')?.textContent === '管理员' && document.querySelectorAll('#actions button').length >= 2`)
	d.wait(`!document.querySelector('#executor-grants').hidden && document.querySelector('#actions .chosen').dataset.action === 'probe'`)
	d.eval(`document.querySelector('#executor-grants').click(); true`)
	d.wait(`document.querySelector('dialog').open && !!document.querySelector('.group-editor input[type=checkbox]')`)
	d.eval(`const fetchGrants = window.fetch.bind(window); window.fetch = (path, options) => {
		if (String(path).includes('tool-grants') && options?.method === 'POST' && !window.rejectGrantSave)
			return new Promise((_, reject) => { window.rejectGrantSave = () => reject(Error('test retry')); });
		return fetchGrants(path, options);
	}; true`)
	d.eval(`document.querySelector('.group-editor input[type=checkbox][value=""]').click(); document.querySelector('.group-entry input').value='CI';
		document.querySelector('.group-entry button').click(); true`)
	d.wait(`document.querySelector('.group-editor input[value="CI"]')?.checked === false`)
	d.eval(`document.querySelector('.group-editor input[value="CI"]').click();
		[...document.querySelectorAll('dialog button')].find(b=>b.textContent==='保存授权').click(); true`)
	d.wait(`document.querySelector('.group-editor').disabled && [...document.querySelectorAll('dialog button')].find(b=>b.textContent==='保存授权').disabled`)
	d.eval(`window.rejectGrantSave(); true`)
	d.wait(`!document.querySelector('.group-editor').disabled && document.querySelector('.group-editor input[value="CI"]').checked`)
	d.eval(`[...document.querySelectorAll('dialog button')].find(b=>b.textContent==='保存授权').click(); true`)
	d.wait(`!document.querySelector('dialog').open`)
	var groups []string
	if l.request("admin", "GET", "/api/executor-grants?bundle="+tool.Digest+"&action=custom.restart", nil, &groups) != 200 || !slices.Equal(groups, []string{"", "CI"}) {
		t.Fatal(groups)
	}
}
