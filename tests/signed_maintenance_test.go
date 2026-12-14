package tests_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/pypto-tools/pto-center/internal/center"
	"github.com/pypto-tools/pto-center/internal/executor"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func (l *lab) addExecutor(name string, first p.Tool, root string) {
	t := l.t
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(l.nodes.Certificate())
	l.add(name, first)
	l.stop(name)
	a := l.agents[name]
	a.ExecutorSocket = filepath.Join(t.TempDir(), "x.sock")
	listener, err := net.Listen("unix", a.ExecutorSocket)
	if err != nil {
		t.Fatal(err)
	}
	host := executor.Host{Directory: filepath.Join(root, name+"-managed"), Systemctl: func(context.Context, ...string) error {
		return errors.New("no maintenance unit on this node")
	}}
	handler, err := executor.New(name, l.nodes.URL, &tls.Config{RootCAs: roots}, l.priv.Public().(ed25519.PublicKey), filepath.Join(root, name+"-journal"), host)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	l.agents[name] = a
	l.start(name)
	l.until(func(s center.State) bool {
		for _, o := range s.Inventory {
			if o.Node == name && o.Tool == p.AgentTool && o.SignedMaintenance {
				return true
			}
		}
		return false
	})
}

func TestSignedMaintenanceFromCenter(t *testing.T) {
	l := newLab(t)
	root := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	const id = "external-example"
	const repo = "org/external-tools"
	if l.request("admin", "POST", "/api/tool-publisher", map[string]any{
		"tool": id, "repository": repo, "repositoryKey": true, "publicKey": []byte(pub),
	}, nil) != 200 {
		t.Fatal("publisher registration failed")
	}
	adapter := []byte(`#!/usr/bin/python3
import json,sys
from pathlib import Path
t=json.load(sys.stdin)
path=Path(` + strconv.Quote(root) + `)/(t["node"]+".version")
v=path.read_text() if path.exists() else ""
data={"presence":"present","installedVersion":v,"runningVersion":v} if v else {"presence":"absent"}
print(json.dumps({"status":"succeeded","data":data}))
`)
	program := []byte(`#!/usr/bin/python3 -I
import json,os
from pathlib import Path
t=json.loads(Path("task.json").read_bytes())
assert t["taskId"]==Path.cwd().name and t["requiresExecutor"]
assert Path("payload").read_text()==t["targetVersion"]
assert os.environ["https_proxy"]==t["updateProxy"] and "PTO_TEST_PARENT_SECRET" not in os.environ
root=Path(` + strconv.Quote(root) + `)
if t["action"]=="custom.note":
    (root/(t["node"]+".note")).write_text(t["params"]["message"])
else:
    (root/(t["node"]+".version")).write_text(t["targetVersion"])
`)
	t.Setenv("PTO_TEST_PARENT_SECRET", "should-not-reach-handler")
	register := func(version string, maintenance []byte) p.Tool {
		t.Helper()
		m := p.Manifest{APIVersion: "pto-center/v1", ID: id, Source: p.Source{Type: "git", Repository: repo},
			Adapter: "adapter", SoftwareVersion: version, MaintenanceProgram: "maintenance",
			Capabilities: []string{"probe", "install", "update", "rollback"},
			SystemActions: map[string]string{"install": p.SignedMaintenance, "update": p.SignedMaintenance,
				"rollback": p.SignedMaintenance, "custom.note": p.SignedMaintenance},
			Actions: []p.Action{{ID: "custom.note", Title: "Note", Effect: "change", Batch: true,
				Input: p.Values{"type": "object", "properties": p.Values{"message": p.Values{"type": "string"}}, "additionalProperties": false}}}}
		manifest, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		release := p.Release{Manifest: manifest, Version: version + "+pto.1", Adapter: adapter, Payload: []byte(version), MaintenanceProgram: maintenance}
		raw, err := json.Marshal(release)
		if err != nil {
			t.Fatal(err)
		}
		b := p.Bundle{Release: release, Signature: ed25519.Sign(priv, raw)}
		var tool p.Tool
		if code, body := l.requestBody("admin", "POST", "/api/register", b); code != 201 {
			t.Fatalf("register: %d %s", code, body)
		} else if err := json.Unmarshal(body, &tool); err != nil {
			t.Fatal(err)
		}
		if tool.MaintenanceDigest != p.Hash(maintenance) {
			t.Fatal("review digest is not the digest of the signed executable")
		}
		b.Release.MaintenanceProgram = []byte("modified after signing")
		if l.request("admin", "POST", "/api/register", b, nil) != 400 {
			t.Fatal("tampered code accepted")
		}
		return tool
	}
	first := register("v1.0.0", program)
	nodes := []string{"signed-a", "signed-b"}
	for i, name := range nodes {
		l.addExecutor(name, first, root)
		if l.request("admin", "POST", "/api/node-update-proxy", map[string]string{"name": name, "expected": "", "proxy": "http://127.0.0.1:" + strconv.Itoa(7890+i)}, nil) != 204 {
			t.Fatal("proxy")
		}
	}
	grant := func(action string) {
		in := map[string]any{"bundle": first.Digest, "action": action, "expectedGroups": []string{}, "groups": []string{"test"}}
		if l.request("admin", "POST", "/api/executor-grants", in, nil) != 200 {
			t.Fatal("grant", action)
		}
	}
	review := func(tool p.Tool, old, groups []string) {
		t.Helper()
		in := map[string]any{"bundle": tool.Digest, "maintenanceDigest": tool.MaintenanceDigest, "expectedGroups": old, "groups": groups}
		if code, body := l.requestBody("admin", "POST", "/api/maintenance-grants", in); code != 200 {
			t.Fatalf("review %d: %s", code, body)
		}
	}
	workflow, err := l.store.SaveWorkflow(center.WorkflowDefinition{Name: "fresh hosts", Bundles: []string{first.Digest}})
	if err != nil {
		t.Fatal(err)
	}
	start := center.WorkflowStart{Workflow: workflow.ID, Revision: workflow.Revision, RequestID: center.Token(), Nodes: nodes}
	if l.request("admin", "POST", "/api/workflow-run", start, nil) != 400 {
		t.Fatal("unapproved workflow accepted")
	}
	grant("install")
	if l.request("admin", "POST", "/api/workflow-run", start, nil) != 400 {
		t.Fatal("action grant alone authorized unreviewed code")
	}
	download := "/api/maintenance-program?bundle=" + first.Digest
	wrong := map[string]any{"bundle": first.Digest, "maintenanceDigest": first.Digest, "expectedGroups": []string{}, "groups": []string{"test"}}
	if l.request("viewer", "GET", download, nil, nil) != 403 ||
		l.request("viewer", "GET", "/api/maintenance-grants?bundle="+first.Digest, nil, nil) != 403 ||
		l.request("viewer", "POST", "/api/maintenance-grants", wrong, nil) != 403 ||
		l.request("admin", "POST", "/api/maintenance-grants", wrong, nil) != 400 {
		t.Fatal("review accepted invalid role or release digest")
	}
	if code, body := l.requestBody("admin", "GET", download, nil); code != 200 || !bytes.Equal(body, program) {
		t.Fatal("review download does not match signed program", code)
	}
	if chrome := os.Getenv("PTO_CHROME"); chrome != "" {
		ui := httptest.NewServer(l.svc.AdminHandler())
		defer ui.Close()
		d := startBrowser(t, chrome)
		d.call("Page.navigate", map[string]any{"url": ui.URL + "/#tools"})
		d.submitLogin("admin", "test-admin")
		d.wait(`document.querySelector('#executor-grants')?.hidden === false && document.querySelector('#actions [data-action=update]').disabled &&
			document.querySelector('#targets').textContent.includes('缺少维护程序批准')`)
		d.eval(`document.querySelector('#executor-grants').click();true`)
		d.wait(`document.querySelector('#dialog code')?.textContent === ` + strconv.Quote(first.MaintenanceDigest) + ` && !!document.querySelector('#dialog fieldset')`)
		d.eval(`const dlg=document.querySelector('#dialog'), grant=id=>dlg.querySelector('[data-grant="'+id+'"][value="test"]'); true`)
		d.wait(`grant('install').checked && ['program','update','rollback','custom.note'].every(id=>!grant(id).checked)`)
		d.eval(`grant('program').click(); dlg.querySelector('button.primary').click();true`)
		d.wait(`!dlg.open && document.querySelector('#targets').textContent.includes('可首次安装')`)
	} else {
		review(first, []string{}, []string{"test"})
	}
	if code, body := l.requestBody("admin", "POST", "/api/workflow-run", start); code != 200 {
		t.Fatalf("workflow: %d %s", code, body)
	}
	for _, name := range nodes {
		run := l.waitWorkflow(start.RequestID, name, "succeeded")
		phases := run.Receipts[0].Phases
		for _, phase := range []string{"preflight", "install", "verify"} {
			if phases[phase].State != "succeeded" {
				t.Fatal(phase, phases)
			}
		}
	}
	second := register("v1.1.0", program)
	grant("update")
	stages := []string{"CI", "User"}
	for i, name := range nodes {
		if err := l.store.SetGroups(name, []string{"test"}, []string{"test", stages[i]}); err != nil {
			t.Fatal(err)
		}
	}
	round := center.RolloutRequest{Bundle: second.Digest, First: stages[0], Next: stages[1]}
	for _, name := range nodes {
		var plan center.Plan
		if code := l.request("admin", "POST", "/api/rollout-preview", round, &plan); code != 200 ||
			len(plan.Tasks) != 1 || plan.Tasks[0].Node != name || plan.Rollout == nil || plan.Rollout.Version != "v1.1.0" {
			t.Fatalf("preview for %s: %d %+v", name, code, plan)
		}
		l.publish("admin", plan)
		l.wait(plan, "succeeded")
		round = center.RolloutRequest{Round: plan.Rollout.ID}
	}
	var observed center.Rollout
	if code := l.request("viewer", "GET", "/api/rollout?id="+round.Round, nil, &observed); code != 200 ||
		!observed.FirstReady || len(observed.Members) != 2 || !observed.Members[0].AtTarget || !observed.Members[1].AtTarget {
		t.Fatalf("rollout did not confirm the upstream version: %d %+v", code, observed)
	}
	if chrome := os.Getenv("PTO_CHROME"); chrome != "" {
		ui := httptest.NewServer(l.svc.AdminHandler())
		defer ui.Close()
		d := startBrowser(t, chrome)
		d.call("Page.navigate", map[string]any{"url": ui.URL + "/?view=versions"})
		d.submitLogin("viewer", "test-viewer")
		d.wait(`document.querySelector('#map-release')?.options.length > 0`)
		d.eval(`const release = document.querySelector('#map-release'); release.value = ` + strconv.Quote(second.Digest) + `; release.dispatchEvent(new Event('change')); true`)
		d.wait(`document.querySelector('#view-summary').textContent.includes('2 台已运行目标版本')`)
	}
	grant("rollback")
	l.run(first, "rollback", nodes, nil, nil, "succeeded")
	grant("custom.note")
	l.run(first, "custom.note", nodes, nil, p.Values{"message": "verified input"}, "succeeded")
	for _, name := range nodes {
		data, err := os.ReadFile(filepath.Join(root, name+".note"))
		if err != nil || string(data) != "verified input" {
			t.Fatal(name, string(data), err)
		}
		entries, err := os.ReadDir(filepath.Join(root, name+"-journal", "requests"))
		if err != nil || len(entries) != 0 {
			t.Fatal("staging not cleaned", entries, err)
		}
	}
	third := register("v1.2.0", append(bytes.Clone(program), []byte("\n# revised maintenance procedure\n")...))
	previewUpdate := center.Selection{Bundle: third.Digest, Action: "update", Nodes: nodes[:1]}
	if l.request("admin", "POST", "/api/preview", previewUpdate, nil) != 400 {
		t.Fatal("new code inherited the previous review")
	}
	review(third, []string{}, []string{"CI"})
	if l.request("admin", "POST", "/api/preview", previewUpdate, nil) != 400 {
		t.Fatal("combined unrelated group grants on a multi-group node")
	}
	review(third, []string{"CI"}, []string{"test"})
	l.run(third, "update", nodes, nil, nil, "succeeded")
	l.run(third, "custom.note", nodes, nil, p.Values{"message": "approved once for both actions"}, "succeeded")
	l.stop(nodes[0])
	params := p.Values{"message": "revoked queued change"}
	queued := l.preview("admin", third, "custom.note", nodes[:1], nil, params)
	l.publish("admin", queued)
	stale := l.preview("admin", third, "custom.note", nodes[1:], nil, params)
	review(third, []string{"test"}, []string{})
	if code := l.request("admin", "POST", "/api/publish", map[string]string{"id": stale.ID}, nil); code != 409 {
		t.Fatal("published stale preview after revocation", code)
	}
	l.start(nodes[0])
	l.wait(queued, "failed")
	if data, err := os.ReadFile(filepath.Join(root, nodes[0]+".note")); err != nil || string(data) != "approved once for both actions" {
		t.Fatal("revoked code executed", string(data), err)
	}
	l.run(second, "rollback", nodes, nil, nil, "succeeded")
}
