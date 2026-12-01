package tests_test

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pypto-tools/pto-center/internal/center"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestDeleteOnlineNode(t *testing.T) {
	l := newLab(t)
	const node = "worker"
	tool := l.bundle("v1")
	invite, err := l.store.Invite(node, "CI", "User")
	if err != nil {
		t.Fatal(err)
	}
	key := center.Token()
	if err := l.store.Enroll(node, invite, key); err != nil {
		t.Fatal(err)
	}
	dial := websocket.Dialer{TLSClientConfig: l.nodes.Client().Transport.(*http.Transport).TLSClientConfig}
	address := "wss" + strings.TrimPrefix(l.nodes.URL, "https") + "/connect"
	header := http.Header{}
	header.Set("Authorization", "Bearer "+key)
	header.Set("X-PTO-Node", node)
	header.Set(p.AgentVersionHeader, "v1")
	header.Set(p.AgentPlatformHeader, "linux/amd64")
	header.Set(p.WorkerInstanceHeader, center.Token())
	header.Set(p.UpdateProxyHeader, "1")
	ws, _, err := dial.Dial(address, header)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	next := func(conn *websocket.Conn) p.Task {
		t.Helper()
		conn.SetReadDeadline(time.Now().Add(4 * time.Second))
		var task p.Task
		if err := conn.ReadJSON(&task); err != nil {
			t.Fatal(err)
		}
		return task
	}
	probe := next(ws)
	observed := p.Inventory{Presence: "present", Installed: "v1", Running: "v1", SchemaVersion: 1,
		Config: p.Values{"maxConcurrent": 4, "label": "old"}}
	if err := ws.WriteJSON(p.Reply{ID: probe.ID, Result: p.Result{Status: "succeeded"}, Inventory: &observed}); err != nil {
		t.Fatal(err)
	}
	l.wait(center.Plan{Tasks: []p.Task{probe}}, "succeeded")
	proxy := map[string]string{"name": node, "expected": "", "proxy": "http://127.0.0.1:7890"}
	if code := l.request("admin", "POST", "/api/node-update-proxy", proxy, nil); code != 204 {
		t.Fatal(code)
	}
	l.reportAs(node, key, `{"services":[]}`, 204)
	w, err := l.store.SaveWorkflow(center.WorkflowDefinition{Name: "setup", Steps: []center.WorkflowStepInput{{Bundle: tool.Digest, Config: p.Values{"maxConcurrent": 8}}}})
	if err != nil {
		t.Fatal(err)
	}
	target := []string{node}
	run := center.WorkflowStart{RequestID: center.Token(), Workflow: w.ID, Revision: w.Revision, Nodes: target, Registrations: []int64{1}}
	if code := l.request("admin", "POST", "/api/workflow-run", run, nil); code != 200 {
		t.Fatal(code)
	}
	running := next(ws)
	if running.Action != "install" {
		t.Fatal(running)
	}
	phases := p.InstallPhases{"install": p.NewPhase("running", "", "installing")}
	if err := ws.WriteJSON(p.Reply{ID: running.ID, Result: p.Result{Status: "progress", Phases: phases}}); err != nil {
		t.Fatal(err)
	}
	l.until(func(s center.State) bool {
		for _, r := range s.Tasks {
			if r.ID == running.ID && r.Result != nil && r.Result.Status == "progress" {
				return true
			}
		}
		return false
	})
	queued := l.preview("admin", tool, "probe", target, nil, nil)
	l.publish("admin", queued)
	unpublished := l.preview("admin", tool, "probe", target, nil, nil)
	remove := map[string]any{"name": node, "registration": 1}
	const path = "/api/delete-node"
	if code := l.request("viewer", "POST", path, remove, nil); code != 403 {
		t.Fatal("viewer", code)
	}
	if code := l.request("admin", "POST", path, map[string]string{"name": node}, nil); code != 400 {
		t.Fatal("unbound deletion", code)
	}
	for i := 0; i < 2; i++ {
		if code := l.request("admin", "POST", path, remove, nil); code != 204 {
			t.Fatal("delete or retry", code)
		}
	}
	ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, _, err = ws.ReadMessage()
	var timeout net.Error
	if err == nil || errors.As(err, &timeout) && timeout.Timeout() {
		t.Fatal("old WebSocket was not disconnected", err)
	}
	l.reportAs(node, key, `{"services":[]}`, 403)
	s, err := l.store.State()
	if err != nil || len(s.Nodes) != 0 || len(s.Inventory) != 0 {
		t.Fatal("removed node remained in live state", s.Nodes, s.Inventory, err)
	}
	result, err := l.store.WorkflowRun(run.RequestID, node)
	if err != nil || len(result.Receipts) != 1 || result.Receipts[0].State != "unknown" || result.Receipts[0].Phases["install"].State != "unknown" {
		t.Fatal("workflow receipt", result.Receipts, err)
	}
	complete := l.wait(center.Plan{Tasks: []p.Task{probe}}, "succeeded")[0]
	cancelled := l.wait(queued, "cancelled")[0]
	if !complete.RemovedNode || !cancelled.RemovedNode || !strings.Contains(cancelled.Result.Summary, "已取消") {
		t.Fatal(complete, cancelled)
	}
	newInvite, err := l.store.Invite(node)
	if err != nil {
		t.Fatal(err)
	}
	if l.store.Enroll(node, invite, key) == nil {
		t.Fatal("old invitation enrolled the new node")
	}
	if l.store.Enroll(node, newInvite, key) == nil {
		t.Fatal("fresh invitation reactivated a retired credential")
	}
	newKey := center.Token()
	if err := l.store.Enroll(node, newInvite, newKey); err != nil {
		t.Fatal(err)
	}
	s, err = l.store.State()
	if err != nil || len(s.Nodes) != 1 {
		t.Fatal(s.Nodes, err)
	}
	fresh := s.Nodes[0]
	if fresh.Registration != 2 || fresh.Seen != 0 || len(fresh.Groups) != 0 || fresh.UpdateProxy != "" || fresh.Status != nil || len(s.Inventory) != 0 {
		t.Fatal("new registration inherited live state", fresh, s.Inventory)
	}
	var versions []any
	if code := l.request("viewer", "GET", "/api/agent-versions?node="+node, nil, &versions); code != 200 || len(versions) != 0 {
		t.Fatal("old Agent versions", code, versions)
	}
	if code := l.request("admin", "POST", path, remove, nil); code != 409 {
		t.Fatal("stale confirmation removed a replacement", code)
	}
	if code := l.request("admin", "POST", "/api/publish", map[string]string{"id": unpublished.ID}, nil); code != 409 {
		t.Fatal("old preview published", code)
	}
	var replay struct{ ID string }
	if code := l.request("admin", "POST", "/api/workflow-run", run, &replay); code != 200 || replay.ID != run.RequestID {
		t.Fatal("lost idempotent historical workflow", code, replay.ID)
	}
	run.RequestID = center.Token()
	for path, input := range map[string]any{
		"/api/workflow-run":      run,
		"/api/preview":           center.Selection{Bundle: tool.Digest, Action: "probe", Nodes: target, Registrations: []int64{1}},
		"/api/node-groups":       map[string]any{"name": node, "registration": 1, "groups": []string{"old"}, "expectedGroups": []string{}},
		"/api/node-update-proxy": map[string]any{"name": node, "registration": 1, "proxy": "http://127.0.0.1:7890", "expected": ""},
	} {
		if code := l.request("admin", "POST", path, input, nil); code != 409 {
			t.Fatal("stale browser operation", path, code)
		}
	}
	l.reportAs(node, key, `{"services":[]}`, 403)
	header.Set("Authorization", "Bearer "+newKey)
	replacement, _, err := dial.Dial(address, header)
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Close()
	freshProbe := next(replacement)
	if freshProbe.Action != "probe" || freshProbe.ID == probe.ID || freshProbe.ID == queued.Tasks[0].ID {
		t.Fatal("replacement received old work", freshProbe)
	}
}

func TestDeleteNodeKeepsRolloutBoundToReviewedMachines(t *testing.T) {
	l := newLab(t)
	old := l.bundle("v1")
	for name, group := range map[string]string{"canary": "CI", "target": "User"} {
		l.add(name, old)
		if err := l.store.SetGroups(name, []string{"test"}, []string{group}); err != nil {
			t.Fatal(err)
		}
	}
	l.run(old, "install", []string{"canary", "target"}, nil, nil, "succeeded")
	newer := l.bundle("v2")
	preview := func(in center.RolloutRequest) center.Plan {
		t.Helper()
		var plan center.Plan
		if code := l.request("admin", "POST", "/api/rollout-preview", in, &plan); code != 200 {
			t.Fatal(code)
		}
		return plan
	}
	start := center.RolloutRequest{Bundle: newer.Digest, First: "CI", Next: "User"}
	round, pendingRound := preview(start), preview(start)
	l.publish("admin", round)
	l.wait(round, "succeeded")
	stageTwo := center.RolloutRequest{Round: round.ID}
	pendingStage := preview(stageTwo)
	l.stop("target")
	remove := func(name string) {
		t.Helper()
		if code := l.request("admin", "POST", "/api/delete-node", map[string]any{"name": name, "registration": 1}, nil); code != 204 {
			t.Fatal(code)
		}
	}
	remove("target")
	l.add("target", old)
	l.run(old, "install", []string{"target"}, nil, nil, "succeeded")
	for _, plan := range []center.Plan{pendingRound, pendingStage} {
		if code := l.request("admin", "POST", "/api/publish", map[string]string{"id": plan.ID}, nil); code != 409 {
			t.Fatal("old preview included a replacement", code)
		}
	}
	got, err := l.store.Rollout(round.ID)
	if err != nil || len(got.Members) != 2 || !got.FirstReady || got.Remaining != 0 || !got.Members[1].Removed {
		t.Fatal("removed second-stage member was eligible", got, err)
	}
	remove("canary")
	got, err = l.store.Rollout(round.ID)
	if err != nil || len(got.Members) != 2 || got.FirstReady || !got.Members[0].Removed || got.Members[0].State != "succeeded" || got.Members[0].Proof == "" {
		t.Fatal("removed canary lost its receipt or substituted for live proof", got, err)
	}
}

func TestBrowserDeleteNode(t *testing.T) {
	chrome := os.Getenv("PTO_CHROME")
	if chrome == "" {
		t.Skip("set PTO_CHROME to test node deletion")
	}
	l := newLab(t)
	oldInvite, err := l.store.Invite("typo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.store.Invite("keep"); err != nil {
		t.Fatal(err)
	}
	ui := httptest.NewServer(l.svc.AdminHandler())
	defer ui.Close()
	d := startBrowser(t, chrome)
	d.call("Page.navigate", map[string]any{"url": ui.URL + "/#hosts/typo"})
	d.submitLogin("viewer", "test-viewer")
	d.wait(`document.querySelector('#role')?.textContent === '只读用户' && document.querySelector('#host-delete').hidden`)
	d.eval(`document.querySelector('#logout').click(); true`)
	d.submitLogin("admin", "test-admin")
	d.wait(`document.querySelector('#role')?.textContent === '管理员'`)
	d.eval(`location.hash='hosts';true`)
	d.wait(`!!document.querySelector('#matrix button[aria-label="删除节点 typo"]')`)
	d.eval(`document.querySelector('#matrix button[aria-label="删除节点 typo"]').click();true`)
	d.wait(`document.querySelector('#dialog').open && document.querySelector('#dialog-title').textContent.includes('typo') && document.activeElement.textContent==='取消'`)
	d.eval(`document.activeElement.click();true`)
	d.wait(`!document.querySelector('#dialog').open && !!document.querySelector('#matrix a[href="#hosts/typo"]')`)
	d.eval(`document.querySelector('#matrix a[href="#hosts/typo"]').click();true`)
	d.wait(`!document.querySelector('#host-delete').hidden && location.hash==='#hosts/typo'`)
	d.eval(`document.querySelector('#host-delete').click();
	  window.deleteFetch=window.fetch;window.fetch=async(...args)=>{
	    if(args[0]==='/api/delete-node') await new Promise(resolve=>window.releaseDelete=resolve);
	    return window.deleteFetch(...args);
	  };
	  const confirmDelete=document.querySelector('.confirm-delete');
	  window.activeDeleteColor=getComputedStyle(confirmDelete).backgroundColor;confirmDelete.click();true`)
	d.wait(`typeof window.releaseDelete==='function' && confirmDelete.disabled &&
	  getComputedStyle(confirmDelete).backgroundColor!==window.activeDeleteColor`)
	d.eval(`window.fetch=window.deleteFetch;window.releaseDelete();true`)
	d.wait(`location.hash==='#hosts' && !document.querySelector('#matrix a[href="#hosts/typo"]') && !!document.querySelector('#matrix a[href="#hosts/keep"]')`)
	d.eval(`location.hash='fleet';true`)
	d.wait(`!!document.querySelector('[data-name="keep"]') && !document.querySelector('[data-name="typo"]')`)
	replacementInvite, err := l.store.Invite("typo")
	if err != nil {
		t.Fatal(err)
	}
	if l.store.Enroll("typo", oldInvite, center.Token()) == nil {
		t.Fatal("a deleted, unused invitation remained valid")
	}
	if err := l.store.Enroll("typo", replacementInvite, center.Token()); err != nil {
		t.Fatal(err)
	}
	d.eval(`location.hash='hosts';true`)
	d.wait(`!!document.querySelector('#matrix button[aria-label="删除节点 keep"]')`)
	d.eval(`document.querySelector('#matrix button[aria-label="删除节点 keep"]').click();true`)
	if code := l.request("admin", "POST", "/api/delete-node", map[string]any{"name": "keep", "registration": 1}, nil); code != 204 {
		t.Fatal(code)
	}
	fresh, err := l.store.Invite("keep")
	if err != nil {
		t.Fatal(err)
	}
	d.eval(`document.querySelector('.confirm-delete').click();true`)
	d.wait(`document.querySelector('#dialog-notice').textContent.includes('节点登记已变更')`)
	if err := l.store.Enroll("keep", fresh, center.Token()); err != nil {
		t.Fatal("an older confirmation deleted the new registration", err)
	}
}

func TestBrowserWorkflowReplayAfterNodeReplacement(t *testing.T) {
	chrome := os.Getenv("PTO_CHROME")
	if chrome == "" {
		t.Skip("set PTO_CHROME to test lost workflow responses")
	}
	for _, tc := range []struct {
		name      string
		committed bool
	}{{"lost-after-commit", true}, {"lost-before-commit", false}} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLab(t)
			tool := l.bundle("v1")
			template, err := l.store.SaveWorkflow(center.WorkflowDefinition{Name: "setup", Bundles: []string{tool.Digest}})
			if err != nil {
				t.Fatal(err)
			}
			enroll := func(name string) {
				t.Helper()
				invite, err := l.store.Invite(name)
				if err != nil {
					t.Fatal(err)
				}
				if err := l.store.Enroll(name, invite, center.Token()); err != nil {
					t.Fatal(err)
				}
			}
			enroll("node-a")
			enroll("node-b")
			ui := httptest.NewServer(l.svc.AdminHandler())
			defer ui.Close()
			d := startBrowser(t, chrome)
			d.call("Page.navigate", map[string]any{"url": ui.URL + "/#workflows"})
			d.submitLogin("admin", "test-admin")
			d.wait(`document.querySelectorAll('#wf-targets input:enabled').length===2`)
			d.eval(fmt.Sprintf(`window.sent=[];window.realStartFetch=window.fetch;
			  window.fetch=async(...args)=>{
			    if(args[0]==='/api/workflow-run' && args[1]?.method==='POST'){
			      sent.push(args[1].body);
			      if(sent.length===1){
			        if(%t) await realStartFetch(...args);
			        throw Error('workflow response lost');
			      }
			    }
			    return realStartFetch(...args);
			  };
			  for(const box of document.querySelectorAll('#wf-targets input')) box.click();
			  document.querySelector('#wf-start').click();true`, tc.committed))
			d.wait(`document.querySelector('#notice').innerText.includes('workflow response lost') && !document.querySelector('#wf-start').disabled`)
			if code := l.request("admin", "POST", "/api/delete-node", map[string]any{"name": "node-b", "registration": 1}, nil); code != 204 {
				t.Fatal(code)
			}
			enroll("node-b")
			// A refresh, a template edit by another operator, and navigating from
			// a different single-host shortcut must all preserve the original request.
			_, err = l.store.SaveWorkflow(center.WorkflowDefinition{ID: template.ID, Revision: template.Revision, Name: "updated", Bundles: []string{tool.Digest}})
			if err != nil {
				t.Fatal(err)
			}
			d.eval(`location.hash='hosts';document.querySelector('#refresh').click();true`)
			d.wait(`state.nodes.some(n=>n.name==='node-b' && n.registration===2) && !!document.querySelector('button[aria-label="在 node-a 上运行工作流"]')`)
			d.eval(`document.querySelector('button[aria-label="在 node-a 上运行工作流"]').click();true`)
			d.wait(`location.hash==='#workflows' && document.querySelector('#wf-revision').textContent==='修订 1' &&
			  document.querySelector('#wf-selection').title==='node-a、node-b' && document.querySelector('#wf-template').disabled &&
			  [...document.querySelectorAll('#wf-targets input')].every(e=>e.disabled) && !document.querySelector('#wf-start').disabled`)
			d.eval(`document.querySelector('#wf-start').click();true`)
			d.wait(`sent.length===2 && sent[0]===sent[1] && JSON.parse(sent[0]).registrations.join(',')==='1,1'`)
			if tc.committed {
				d.wait(`document.querySelector('#wf-run').value===JSON.parse(sent[0]).requestId && document.querySelector('#wf-start').disabled`)
			} else {
				d.wait(`document.querySelector('#notice').innerText.includes('节点登记已变更') && document.querySelector('#wf-start').disabled &&
				  document.querySelectorAll('#wf-targets input:checked').length===0 && !!document.querySelector('#wf-targets input:enabled')`)
				d.eval(`document.querySelector('#wf-targets input[value="node-b"]').click();document.querySelector('#wf-start').click();true`)
				d.wait(`sent.length===3 && document.querySelector('#wf-run').value===JSON.parse(sent[2]).requestId &&
				  JSON.parse(sent[2]).requestId!==JSON.parse(sent[0]).requestId && JSON.parse(sent[2]).registrations.join(',')==='2'`)
			}
			catalog, err := l.store.Workflows(0)
			if err != nil || len(catalog.Runs) != 1 {
				t.Fatal("expected exactly one run", catalog.Runs, err)
			}
		})
	}
}
