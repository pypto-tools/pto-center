package tests_test

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/pypto-tools/pto-center/internal/center"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestWorkflowUsesEachHostUpdateProxy(t *testing.T) {
	l := newLab(t)
	manifest, err := os.ReadFile("../examples/demo-info/pto-tool.json")
	if err != nil {
		t.Fatal(err)
	}
	// An unproxied request cannot reach this local origin. Each simulated proxy
	// accepts only its own node and supplies the version the Agent reads back.
	adapter := []byte(`#!/usr/bin/python3
import json, os, sys, urllib.request
from pathlib import Path
task = json.load(sys.stdin)
installed = Path(os.environ["PTO_TOOL_DIR"]) / "version"
if task["action"] == "install":
    with urllib.request.urlopen("http://127.0.0.1:1/" + task["node"], timeout=3) as res:
        installed.write_bytes(res.read())
current = installed.read_text() if installed.exists() else ""
print(json.dumps({"status":"succeeded", "data":{"presence":"present" if current else "absent",
    "installedVersion":current, "runningVersion":current}}))
`)
	release := p.Release{Manifest: manifest, Version: "v1", Adapter: adapter}
	raw, err := json.Marshal(release)
	if err != nil {
		t.Fatal(err)
	}
	var tool p.Tool
	if code := l.request("admin", "POST", "/api/register", p.Bundle{Release: release, Signature: ed25519.Sign(l.priv, raw)}, &tool); code != 201 {
		t.Fatal(code)
	}
	nodes := []string{"proxy-a", "proxy-b"}
	for _, node := range nodes {
		l.add(node, tool)
		l.stop(node)
	}
	workflow, err := l.store.SaveWorkflow(center.WorkflowDefinition{Name: "双机安装", Bundles: []string{tool.Digest}})
	if err != nil {
		t.Fatal(err)
	}
	start := center.WorkflowStart{RequestID: center.Token(), Workflow: workflow.ID, Revision: workflow.Revision, Nodes: nodes}
	if code := l.request("admin", "POST", "/api/workflow-run", start, nil); code != 200 {
		t.Fatal(code)
	}
	set := func(role, node, expected, address string, want int) {
		t.Helper()
		change := map[string]string{"name": node, "expected": expected, "proxy": address}
		if code := l.request(role, "POST", "/api/node-update-proxy", change, nil); code != want {
			t.Fatalf("set %s %s: %d, want %d", node, role, code, want)
		}
	}
	set("viewer", nodes[0], "", "http://other", 403)
	set("admin", nodes[0], "", "http://user:password@other", 400)
	set("admin", "unknown", "", "http://other", 404)
	hits := make([]atomic.Int32, len(nodes))
	urls := make([]string, len(nodes))
	for i, node := range nodes {
		index, name := i, node
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !r.URL.IsAbs() || r.URL.Host != "127.0.0.1:1" || r.URL.Path != "/"+name {
				t.Errorf("wrong request at %s proxy: %s", name, r.URL)
				http.Error(w, "wrong node or origin", 400)
				return
			}
			hits[index].Add(1)
			w.Write([]byte("v1"))
		}))
		t.Cleanup(proxy.Close)
		urls[i] = proxy.URL
		set("admin", name, "", proxy.URL, 204)
		set("admin", name, "", "http://stale", 409)
	}
	for _, node := range nodes {
		l.start(node)
	}
	for i, node := range nodes {
		run := l.waitWorkflow(start.RequestID, node, "succeeded")
		if !run.Receipts[0].Verified || hits[i].Load() != 1 {
			t.Fatal(node, hits[i].Load(), run)
		}
	}
	set("admin", nodes[0], urls[0], "", 204)
	reopened, err := center.Open(l.storeDir, l.priv.Public().(ed25519.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	state, err := reopened.State()
	if err != nil || len(state.Nodes) != 2 || state.Nodes[0].UpdateProxy != "" || string(state.Nodes[1].UpdateProxy) != urls[1] {
		t.Fatal("saved per-host settings", state.Nodes, err)
	}
}
