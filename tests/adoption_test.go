package tests_test

import (
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

// The three nodes become busy in different phases. Only the released node may
// change, and a new preflight and a new authorization precede its single write.
func TestSignedAdoption(t *testing.T) {
	l := newLab(t)
	dir := t.TempDir()
	adapter := []byte(`#!/usr/bin/python3
import json,sys
from pathlib import Path
t=json.load(sys.stdin)
root=Path(` + strconv.Quote(dir) + `)
node=t["node"]
if node=="late" and (root/"waiting").exists() and not (root/"free").exists():
    (root/"unexpected-probe").touch()
    raise SystemExit(1)
done=(root/(node+".done")).exists()
v=t["targetVersion"] if done else "v3.3.1"
data={"presence":"present","installedVersion":v,"runningVersion":v,"capabilities":["probe","custom.adopt-check"]}
if not (root/"ready").exists():
    data={"presence":"absent"}
elif done:
    data["management"]={"state":"managed","provider":"PTO","entry":"/usr/local/bin/tmux"}
else:
    data["management"]={"state":"migrate","identity":"tmux-3.3a-2.aarch64","entry":"/usr/bin/tmux","destination":"/usr/local/bin/tmux","provider":"RPM","impact":"移除原 RPM"}
    data["capabilities"].append("custom.adopt")
    if node=="busy" and not (root/"free").exists():
        data["idleBlockers"]={"custom.adopt":"2 个服务端"}
print(json.dumps({"status":"succeeded","data":data}))
`)
	program := []byte(`#!/usr/bin/python3 -I
import json
from pathlib import Path
root=Path(` + strconv.Quote(dir) + `)
t=json.loads(Path("task.json").read_text())
assert t["adoption"]["version"]=="v3.3.1" and t["adoption"]["identity"]=="tmux-3.3a-2.aarch64"
node=t["node"]
assert node!="busy"
if node=="late" and not (root/"free").exists():
    (root/"waiting").touch()
    Path("result.json").write_text(json.dumps({"status":"waiting-idle","summary":"new session"}))
    raise SystemExit(75)
with (root/(node+".done")).open("x") as f:
    f.write(t["taskId"])
`)
	m := p.Manifest{APIVersion: "pto-center/v1", ID: "tmux", Source: p.Source{Type: "git", Repository: "pypto-tools/pto-external-tools"},
		Adapter: "adapter", Capabilities: []string{"probe"}, MaintenanceProgram: "maintenance",
		Actions: []p.Action{{ID: p.AdoptCheck, Title: "接管检查", Effect: "read", Batch: true},
			{ID: p.Adopt, Title: "接管并迁移", Effect: "change", Batch: true,
				Input: p.Values{"type": "object", "properties": p.Values{"note": p.Values{"type": "string"}}, "additionalProperties": false}}},
		SystemActions: map[string]string{p.Adopt: p.SignedMaintenance}}
	manifest, _ := json.Marshal(m)
	release := p.Release{Manifest: manifest, Version: "v3.8.0", Adapter: adapter, MaintenanceProgram: program}
	raw, _ := json.Marshal(release)
	payload, _ := json.Marshal(p.Bundle{Release: release, Signature: ed25519.Sign(l.priv, raw)})
	tool, err := l.store.Register(payload)
	if err != nil {
		t.Fatal(err)
	}
	nodes := []string{"busy", "late", "idle"}
	for _, node := range nodes {
		l.addExecutor(node, tool, dir)
	}
	for _, path := range []string{"/api/executor-grants", "/api/maintenance-grants"} {
		in := map[string]any{"bundle": tool.Digest, "action": p.Adopt, "expectedGroups": []string{}, "groups": []string{"test"}, "maintenanceDigest": tool.MaintenanceDigest}
		if code, body := l.requestBody("admin", "POST", path, in); code != 200 {
			t.Fatalf("grant %d %s", code, body)
		}
	}
	if err = os.WriteFile(filepath.Join(dir, "ready"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	l.run(tool, p.AdoptCheck, nodes, nil, nil, "succeeded")
	var d devTools
	chrome := os.Getenv("PTO_CHROME")
	if chrome != "" {
		ui := httptest.NewServer(l.svc.AdminHandler())
		defer ui.Close()
		d = startBrowser(t, chrome)
		d.call("Page.navigate", map[string]any{"url": ui.URL + "/#tools"})
		d.submitLogin("admin", "test-admin")
		d.wait(`!!document.querySelector('#actions [data-action="custom.adopt-check"]')`)
		d.eval(`const q = s => document.querySelector(s); q('#actions [data-action="custom.adopt"]').click();true`)
		d.wait(`q('#targets').textContent.includes('2 个服务端')`)
		d.eval(`q('#targets [data-target="busy"]').click();
			const note=q('#inputs [aria-label="note"]');note.value='keep <b>literal</b>';
			note.dispatchEvent(new Event('input'));q('#preview').click();true`)
		d.wait(`q('#dialog').open && ['v3.3.1','tmux-3.3a-2.aarch64','/usr/bin/tmux','/usr/local/bin/tmux','移除原 RPM','等待空闲','自动复查',
			'{"note":"keep <b>literal</b>"}'].every(s=>q('#dialog').innerText.includes(s))`)
		d.eval(`q('#close').click();true`)
	}
	plan := l.preview("admin", tool, p.Adopt, nodes, nil, nil)
	l.publish("admin", plan)
	records := l.wait(plan, p.WaitingIdle, "succeeded")
	if _, err := os.Stat(filepath.Join(dir, "unexpected-probe")); !os.IsNotExist(err) {
		t.Fatal("pre-write refusal triggered a post-write probe while waiting")
	}
	ids := map[string]string{}
	for _, r := range records {
		ids[r.Node] = r.ID
		if (r.Node == "idle") != (r.State == "succeeded") || r.State == p.WaitingIdle && r.Result.RetryAt == 0 {
			t.Fatalf("first attempt %+v", r)
		}
	}
	if chrome != "" {
		d.eval(`location.hash='history';location.reload();true`)
		d.wait(`!!document.querySelector('#history-table .cancel-wait')`)
		d.eval(`[...document.querySelectorAll('#history-table tr')].find(r=>r.innerText.includes('busy')&&r.querySelector('.cancel-wait')).querySelector('.cancel-wait').click();true`)
		d.wait(`document.querySelector('#dialog[open]')?.innerText.includes('确认取消等待')`)
		d.eval(`[...document.querySelectorAll('#dialog button')].find(b=>b.textContent==='确认取消等待').click();true`)
		d.wait(`!document.querySelector('#dialog').open && document.querySelector('#history-table').textContent.includes('已取消')`)
	} else if code := l.request("admin", "POST", "/api/cancel-wait", map[string]string{"taskId": ids["busy"]}, nil); code != 200 {
		t.Fatal(code)
	}
	// Advance the due time without imposing a minute of wall-clock time on CI.
	if err = os.WriteFile(filepath.Join(dir, "free"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", filepath.Join(l.storeDir, "center.sqlite")+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`UPDATE tasks SET result=json_set(CAST(result AS TEXT),'$.retryAt',0) WHERE state='waiting-idle'`); err != nil {
		t.Fatal(err)
	}
	l.run(tool, "probe", nodes, nil, nil, "succeeded")
	for _, r := range l.wait(plan, "succeeded", "cancelled") {
		data, err := os.ReadFile(filepath.Join(dir, r.Node+".done"))
		if r.Node == "busy" {
			if r.State != "cancelled" || !os.IsNotExist(err) {
				t.Fatal("cancelled task modified host")
			}
		} else if r.State != "succeeded" || err != nil || string(data) != ids[r.Node] {
			t.Fatalf("wrong receipt %+v %v", r, err)
		}
	}
}
