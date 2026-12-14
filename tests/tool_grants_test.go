package tests_test

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/pypto-tools/pto-center/internal/center"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestToolGrantSnapshot(t *testing.T) {
	l := newLab(t)
	manifest, _ := json.Marshal(p.Manifest{
		APIVersion: "pto-center/v1", ID: "cli", Source: p.Source{Type: "git", Repository: "org/cli"},
		Adapter: "adapter", MaintenanceProgram: "maintenance",
		Capabilities:  []string{"probe", "install", "update", "rollback"},
		SystemActions: map[string]string{"install": p.SignedMaintenance, "update": p.SignedMaintenance, "rollback": p.SignedMaintenance},
	})
	register := func(version, program string) p.Tool {
		r := p.Release{Manifest: manifest, Adapter: []byte("fixture"), MaintenanceProgram: []byte(program), Version: version}
		raw, _ := json.Marshal(r)
		var tool p.Tool
		if l.request("admin", "POST", "/api/register", p.Bundle{Release: r, Signature: ed25519.Sign(l.priv, raw)}, &tool) != 201 {
			t.Fatal("register")
		}
		return tool
	}
	first := register("v1", "one")
	second := register("v2", "one")
	changed := register("v3", "two")
	type grants struct {
		Program []string            `json:"program"`
		Actions map[string][]string `json:"actions"`
	}
	snapshot := func(role string) map[string]grants {
		var state struct {
			Grants map[string]grants `json:"toolGrants"`
		}
		if l.request(role, "GET", "/api/state", nil, &state) != 200 {
			t.Fatal("state")
		}
		return state.Grants
	}
	matrix := func() grants {
		return grants{[]string{}, map[string][]string{"install": {}, "update": {}, "rollback": {}}}
	}
	save := func(role, digest string, old, next grants, want int) {
		t.Helper()
		body := map[string]any{"bundle": first.Digest, "maintenanceDigest": digest, "expected": old, "groups": next}
		if code, data := l.requestBody(role, "POST", "/api/tool-grants", body); code != want {
			t.Fatalf("save = %d, want %d: %s", code, want, data)
		}
	}
	initial := snapshot("admin")
	if !reflect.DeepEqual(initial[first.Digest], matrix()) {
		t.Fatal(initial)
	}
	next := matrix()
	next.Program, next.Actions["update"], next.Actions["install"] = []string{"CI"}, []string{"CI"}, []string{"", "User"}
	save("viewer", first.MaintenanceDigest, matrix(), next, 403)
	save("admin", changed.MaintenanceDigest, matrix(), next, 400)
	invalid := matrix()
	invalid.Program, invalid.Actions["update"] = next.Program, []string{strings.Repeat("x", 81)}
	save("admin", first.MaintenanceDigest, matrix(), invalid, 400)
	delete(invalid.Actions, "update")
	save("admin", first.MaintenanceDigest, matrix(), invalid, 400)
	invalid.Actions["probe"] = []string{"CI"}
	save("admin", first.MaintenanceDigest, matrix(), invalid, 400)
	if !reflect.DeepEqual(initial, snapshot("admin")) {
		t.Fatal("incomplete save changed grants")
	}
	save("admin", first.MaintenanceDigest, matrix(), next, 204)
	if snapshot("viewer") != nil {
		t.Fatal("viewer received grants")
	}
	stale := matrix()
	stale.Program = next.Program
	save("admin", first.MaintenanceDigest, stale, matrix(), 409)
	got := snapshot("admin")
	if !reflect.DeepEqual(got[first.Digest], next) || !reflect.DeepEqual(got[second.Digest], next) ||
		!reflect.DeepEqual(got[changed.Digest], (grants{[]string{}, next.Actions})) {
		t.Fatalf("stale overwrite or incorrect scope reuse: %+v", got)
	}
	save("admin", first.MaintenanceDigest, next, matrix(), 204)
	if !reflect.DeepEqual(initial, snapshot("admin")) {
		t.Fatal("revocation did not clear all grants")
	}
}

func TestBrowserToolReadiness(t *testing.T) {
	chrome := os.Getenv("PTO_CHROME")
	if chrome == "" {
		t.Skip("set PTO_CHROME to test the grant matrix")
	}
	l := newLab(t)
	root := t.TempDir()
	marker := filepath.Join(root, "ready")
	adapter := []byte(`#!/usr/bin/python3
from pathlib import Path
import json, sys
node = json.load(sys.stdin)["node"]
data = {"presence":"absent","capabilities":["probe","install"]}
if Path(` + strconv.Quote(marker) + `).exists():
    version = "v1.5.30" if node == "current" else "v1.5.17"
    data = {"presence":"present","installedVersion":version,"runningVersion":version,"capabilities":["probe","update","rollback"]}
    if node == "standalone":
        data["capabilities"] = ["probe","custom.adopt-check","custom.adopt"]
        data["management"] = {"state":"migrate","provider":"standalone","entry":"/usr/local/bin/agy",
            "destination":"/usr/local/bin/agy","identity":"agy v1.5.17","digest":"1"*64}
    if node == "blocked":
        data["capabilities"] = ["probe","custom.adopt-check"]
        data["management"] = {"state":"blocked","reason":"目录须归 root 所有：/usr/local/bin"}
print(json.dumps({"status":"succeeded","data":data}))
`)
	m := p.Manifest{
		APIVersion: "pto-center/v1", ID: "antigravity", Source: p.Source{Type: "git", Repository: "pypto-tools/pto-external-tools"},
		Adapter: "adapter", MaintenanceProgram: "maintenance", SoftwareVersion: "v1.5.30",
		Capabilities: []string{"probe", "install", "update", "rollback"},
		Actions: []p.Action{{ID: p.AdoptCheck, Title: "接管检查", Effect: "read", Batch: true},
			{ID: p.Adopt, Title: "接管并迁移", Effect: "change", Batch: true}},
		SystemActions: map[string]string{"install": p.SignedMaintenance, "update": p.SignedMaintenance,
			"rollback": p.SignedMaintenance, p.Adopt: p.SignedMaintenance},
	}
	manifest, _ := json.Marshal(m)
	r := p.Release{Manifest: manifest, Adapter: adapter, MaintenanceProgram: []byte("unused"), Version: "v1.5.30+pto.2"}
	raw, _ := json.Marshal(r)
	var tool p.Tool
	if l.request("admin", "POST", "/api/register", p.Bundle{Release: r, Signature: ed25519.Sign(l.priv, raw)}, &tool) != 201 {
		t.Fatal("register")
	}
	nodes := []string{"managed", "current", "standalone", "blocked"}
	for _, name := range nodes {
		l.addExecutor(name, tool, root)
		if err := l.store.SetGroups(name, []string{"test"}, []string{"CI", "User"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	l.run(tool, "probe", nodes, nil, nil, "succeeded")
	ui := httptest.NewServer(l.svc.AdminHandler())
	defer ui.Close()
	d := startBrowser(t, chrome)
	d.call("Page.navigate", map[string]any{"url": ui.URL + "/#tools"})
	d.submitLogin("admin", "test-admin")
	d.wait(`document.querySelector('#executor-grants')?.hidden === false`)
	d.eval(`const q=s=>document.querySelector(s), row=n=>q('[data-target="'+n+'"]').closest('label').textContent,
		update=q('#actions [data-action=update]'), edit=q('#executor-grants'), summary=q('#tool-readiness'),
		box=(action,group)=>q('[data-grant="'+action+'"][value="'+group+'"]'),
		save=()=>q('#dialog button.primary').click(); true`)
	d.wait(`update.disabled && row('managed').includes('缺少维护程序批准和更新授权') &&
		row('standalone').includes('需要接管') && row('current').includes('已是目标版本') &&
		row('blocked').includes('目录须归 root 所有') && summary.textContent.includes('0 台可更新')`)
	d.eval(`const oldAgent=observation('standalone','pto-agent'); oldAgent.adoptionReady=false; targets(); true`)
	d.wait(`row('standalone').includes('升级 Agent 和执行器') && !row('managed').includes('升级 Agent')`)
	d.eval(`oldAgent.adoptionReady=true; targets(); true`)
	d.eval(`edit.click(); box('program','CI').click(); box('update','User').click(); true`)
	d.wait(`q('.grant-warning').textContent.includes('User 尚未批准维护程序') && box('update','User').closest('td').classList.contains('pending-approval')`)
	d.eval(`save(); true`)
	d.wait(`!q('#dialog').open && update.disabled && row('managed').includes('同一分组')`)
	selection := center.Selection{Bundle: tool.Digest, Action: "update", Nodes: []string{"managed"}}
	if l.request("admin", "POST", "/api/preview", selection, nil) != 400 {
		t.Fatal("split group approval accepted")
	}
	d.eval(`edit.click(); box('update','CI').click(); box('custom.adopt','CI').click(); save(); true`)
	d.wait(`!q('#dialog').open && !update.disabled && row('managed').includes('可更新到 v1.5.30') &&
		row('standalone').includes('可接管') && summary.textContent.includes('1 台可更新')`)
	d.eval(`const managed = state.nodes.find(n => n.name === 'managed');
		managed.updateProxy = 'http://127.0.0.1:7890'; targets(); true`)
	d.wait(`managed.canProxy && !update.disabled && summary.textContent.includes('1 台可更新')`)
	d.eval(`managed.canProxy = false; targets(); true`)
	d.wait(`update.disabled && row('managed').includes('不支持更新代理') &&
		summary.textContent.includes('0 台可更新') && !summary.querySelector('button') &&
		['pto-agent','pto-executor','pto-center'].every(id => {
			const component = {manifest:{id}};
			return targetHint(managed,'update',component) === targetHint({...managed,updateProxy:''},'update',component);
		})`)
	d.eval(`managed.updateProxy = ''; targets(); true`)
	d.wait(`!update.disabled && summary.textContent.includes('1 台可更新')`)
	d.eval(`q('#all').click();true`)
	d.wait(`update.disabled && !!summary.querySelector('button')`)
	d.eval(`summary.querySelector('button').click();true`)
	d.wait(`!update.disabled && update.getAttribute('aria-pressed') === 'true' &&
		document.querySelectorAll('#targets :checked').length===1 && q('[data-target=managed]').checked`)
	d.eval(`q('#preview').click(); true`)
	d.wait(`q('#dialog').open && q('#dialog').innerText.includes('managed') && q('#dialog').innerText.includes('1 台目标机器')`)
	d.eval(`q('#close').click(); location.hash='#hosts/blocked';true`)
	d.wait(`q('#host-tools-table').innerText.includes('最近登记版本的维护状态') &&
		q('#host-tools-table').innerText.includes('目录须归 root 所有')`)
	d.eval(`q('#host-tools-table .host-tool-link').click();true`)
	d.wait(`location.hash==='#tools' && q('[data-target=blocked]').checked && q('#actions .chosen').dataset.action==='probe' &&
		document.querySelectorAll('#targets :checked').length===1 && q('#actions [data-action=update]').disabled`)
}
