package tests_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pypto-tools/pto-center/internal/center"
)

type devTools struct {
	t    *testing.T
	conn *websocket.Conn
	id   int
}

func (d *devTools) call(method string, params any) json.RawMessage {
	d.t.Helper()
	d.id++
	if err := d.conn.WriteJSON(map[string]any{"id": d.id, "method": method, "params": params}); err != nil {
		d.t.Fatal(err)
	}
	d.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		var reply struct {
			ID     int
			Result json.RawMessage
			Error  any
		}
		if err := d.conn.ReadJSON(&reply); err != nil {
			d.t.Fatal(err)
		}
		if reply.ID != d.id {
			continue
		}
		if reply.Error != nil {
			d.t.Fatal(reply.Error)
		}
		return reply.Result
	}
}
func (d *devTools) eval(expression string) bool {
	d.t.Helper()
	raw := d.call("Runtime.evaluate", map[string]any{"expression": expression, "returnByValue": true})
	var result struct {
		Result           struct{ Value any }
		ExceptionDetails any
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		d.t.Fatal(err)
	}
	if result.ExceptionDetails != nil {
		d.t.Fatalf("%s: %s", expression, raw)
	}
	return result.Result.Value == true
}
func (d *devTools) wait(expr string) {
	d.t.Helper()
	for end := time.Now().Add(12 * time.Second); time.Now().Before(end); {
		if d.eval(expr) {
			return
		}
		time.Sleep(60 * time.Millisecond)
	}
	d.t.Fatalf("browser condition timed out: %s", expr)
}
func (d *devTools) submitLogin(username, password string) {
	d.t.Helper()
	d.wait(`typeof webSession !== 'undefined' && !!document.querySelector('#login-form:not([inert])')`)
	userJSON, _ := json.Marshal(username)
	passJSON, _ := json.Marshal(password)
	d.eval(fmt.Sprintf(`document.querySelector('#username').value=%s;
		document.querySelector('#password').value=%s; document.querySelector('#login-form').requestSubmit(); true`, userJSON, passJSON))
}

func startBrowser(t *testing.T, chrome string) devTools {
	t.Helper()
	profile := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, chrome, "--headless=new", "--disable-gpu", "--no-sandbox", "--disable-dev-shm-usage", "--disable-background-networking", "--remote-debugging-port=0", "--user-data-dir="+profile, "about:blank")
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait(); close(exited) }()
	var conn *websocket.Conn
	t.Cleanup(func() {
		if conn != nil {
			// Let the browser flush its profile and stop its renderers itself.
			conn.SetWriteDeadline(time.Now().Add(time.Second))
			err := conn.WriteJSON(map[string]any{"id": 1 << 30, "method": "Browser.close"})
			conn.Close()
			if err == nil {
				select {
				case <-exited:
				case <-time.After(5 * time.Second):
				}
			}
		}
		// Also cover failed startup and children of an unresponsive browser.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		cancel()
		<-exited
		// A renderer exiting alongside Chrome can still finish a filesystem call.
		for until := time.Now().Add(3 * time.Second); ; {
			err := os.RemoveAll(profile)
			if err == nil {
				break
			}
			if !errors.Is(err, syscall.ENOTEMPTY) || time.Now().After(until) {
				t.Errorf("remove Chromium profile: %v", err)
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
	})
	startup, stopStartup := context.WithTimeout(ctx, 90*time.Second)
	defer stopStartup()
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	var debuggerURL string
	var startupErr error
	for debuggerURL == "" {
		select {
		case <-startup.Done():
			t.Fatalf("Chromium debugger unavailable: %v (last probe: %v)", startup.Err(), startupErr)
		case err := <-exited:
			t.Fatalf("Chromium exited during startup: %v", err)
		case <-poll.C:
		}
		lines, err := os.ReadFile(filepath.Join(profile, "DevToolsActivePort"))
		if err != nil {
			startupErr = err
			continue
		}
		port, _, complete := strings.Cut(string(lines), "\n")
		if !complete || port == "" {
			continue
		}
		address := "http://127.0.0.1:" + port
		probe, err := http.NewRequestWithContext(startup, http.MethodGet, address+"/json/version", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(probe)
		if err != nil {
			startupErr = err
			continue
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			startupErr = fmt.Errorf("Chrome DevTools responded %s", res.Status)
			continue
		}
		debuggerURL = address
	}
	// Creating a target is a side effect. Submit it once and allow a cold renderer to start.
	req, err := http.NewRequestWithContext(startup, http.MethodPut, debuggerURL+"/json/new?about:blank", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("create Chromium test page: %v", err)
	}
	var target struct{ WebSocketDebuggerURL string }
	err = json.NewDecoder(res.Body).Decode(&target)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || err != nil || target.WebSocketDebuggerURL == "" {
		t.Fatalf("invalid Chromium test page: %s, %v", res.Status, err)
	}
	conn, _, err = websocket.DefaultDialer.DialContext(startup, target.WebSocketDebuggerURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	stopStartup()
	poll.Stop()
	d := devTools{t: t, conn: conn}
	return d
}

func TestBrowserWebLogin(t *testing.T) {
	chrome := os.Getenv("PTO_CHROME")
	if chrome == "" {
		t.Skip("set PTO_CHROME to test browser sessions")
	}
	l := newLab(t)
	ui := httptest.NewServer(l.svc.AdminHandler())
	defer ui.Close()
	d := startBrowser(t, chrome)
	d.call("Page.navigate", map[string]any{"url": ui.URL + "/#tools"})
	d.wait(`location.pathname === '/login' && !!document.getElementById('login-form') && !document.getElementById('tool-list')`)
	d.wait(`document.querySelector('link[rel=icon]')?.href === document.querySelector('.brand-mark')?.src &&
		document.querySelector('.brand-mark').naturalWidth > 0`)
	d.submitLogin("admin", "incorrect")
	d.wait(`document.querySelector('#login-message').textContent.includes('账号或密码错误') && !document.querySelector('#password').value`)
	d.submitLogin("viewer", "test-viewer")
	d.wait(`location.pathname === '/' && location.hash === '#tools' && document.querySelector('#role')?.textContent === '只读用户' && document.querySelector('#new-publisher').hidden`)
	d.wait(`document.querySelector('header .brand-mark')?.naturalWidth > 0`)
	d.call("Page.reload", map[string]any{})
	d.wait(`document.querySelector('#role')?.textContent === '只读用户'`)
	d.eval(`document.querySelector('#logout').click(); true`)
	d.wait(`location.pathname === '/login' && !!document.querySelector('#login-form') && !document.querySelector('#tool-list')`)
	d.call("Page.reload", map[string]any{})
	d.submitLogin("admin", "test-admin")
	d.wait(`document.querySelector('#role')?.textContent === '管理员' && !document.querySelector('#new-publisher').hidden`)
}

func TestBrowserVersionActions(t *testing.T) {
	chrome := os.Getenv("PTO_CHROME")
	if chrome == "" {
		t.Skip("set PTO_CHROME to test version selection")
	}
	l := newLab(t)
	older := l.bundle("v0.2.2")
	middle := l.bundle("v0.2.10")
	newer := l.bundle("v0.3.0")
	l.add("canary-a", older)
	l.add("canary-b", older)
	l.run(older, "install", []string{"canary-a"}, nil, nil, "succeeded")
	l.run(newer, "install", []string{"canary-b"}, nil, nil, "succeeded")
	ui := httptest.NewServer(l.svc.AdminHandler())
	defer ui.Close()
	d := startBrowser(t, chrome)
	d.call("Page.navigate", map[string]any{"url": ui.URL + "/#tools"})
	d.submitLogin("admin", "test-admin")
	d.wait(`!!document.querySelector('#actions [data-action=probe]')`)
	d.eval(`const op = id => document.querySelector('#actions [data-action="' + id + '"]');
		const node = id => document.querySelector('#targets [data-target="' + id + '"]');
		const release = digest => {const s = document.querySelector('#tool-list select'); s.value=digest; s.dispatchEvent(new Event('change'));};
		const allowed = (up, down) => op('update').disabled === !up && op('rollback').disabled === !down; true`)
	d.eval(fmt.Sprintf(`release(%q); true`, middle.Digest))
	d.wait(`allowed(true, true)`)
	d.eval(`node('canary-b').click(); true`)
	d.wait(`allowed(false, true) && node('canary-b').checked`)
	d.eval(`node('canary-a').click(); true`)
	d.wait(`allowed(false, false) && op('probe').getAttribute('aria-pressed') === 'true' &&
		document.querySelector('#selection-summary').textContent.includes('请分别选择')`)
	d.eval(`node('canary-b').click(); true`)
	d.wait(`allowed(true, false) && node('canary-a').checked`)
	d.eval(fmt.Sprintf(`release(%q); true`, older.Digest))
	d.wait(`allowed(false, false) && node('canary-a').checked &&
		document.querySelector('#selection-summary').textContent.includes('已是目标版本')`)
	d.eval(`document.querySelector('#none').click(); true`)
	d.wait(`allowed(false, true)`)
	d.eval(`op('rollback').click(); true`)
	d.wait(`node('canary-a').disabled && !node('canary-b').disabled`)
	d.eval(`node('canary-b').click(); document.querySelector('#preview').click(); true`)
	d.wait(`document.querySelector('#dialog[open]')?.innerText.includes('回退版本')`)
	d.eval(`document.querySelector('#close').click(); const category = document.querySelector('#tool-category');
		category.value='external'; category.dispatchEvent(new Event('change')); true`)
	d.wait(`document.querySelector('#operations').hidden && !document.querySelector('#tool-list select') &&
		!document.querySelector('#tool-empty').hidden && document.querySelector('#tool-empty').textContent.includes('外部工具')`)
}

func TestBrowserTransientNotifications(t *testing.T) {
	chrome := os.Getenv("PTO_CHROME")
	if chrome == "" {
		t.Skip("set PTO_CHROME to test notification lifetimes")
	}
	l := newLab(t)
	ui := httptest.NewServer(l.svc.AdminHandler())
	defer ui.Close()
	d := startBrowser(t, chrome)
	d.call("Page.navigate", map[string]any{"url": ui.URL + "/#tools"})
	d.wait(`typeof webSession !== 'undefined'`)
	// Keep real browser timer replacement/cancellation, but run the two notice
	// lifetimes faster and drive the background poll on demand.
	d.eval(`const nativeTimeout = window.setTimeout.bind(window), nativeInterval = window.setInterval.bind(window);
		window.setTimeout = (fn, ms, ...args) => {
		  if (ms === 5000 || ms === 12000) {
		    window.lastTimer = {ms, fn};
		    return nativeTimeout(fn, ms / 6, ...args);
		  }
		  return nativeTimeout(fn, ms, ...args);
		};
		window.setInterval = (fn, ms, ...args) => {
		  if (ms === 8000) { window.poll = fn; return 0; }
		  return nativeInterval(fn, ms, ...args);
		};
		window.q = selector => document.querySelector(selector); true`)
	d.submitLogin("admin", "incorrect")
	d.wait(`q('#login-message').textContent.includes('账号或密码错误') && lastTimer.ms === 12000`)
	d.wait(`q('#login-message:empty') !== null`)
	d.submitLogin("admin", "test-admin")
	d.wait(`q('#role')?.textContent === '管理员' && typeof poll === 'function'`)

	d.eval(`const realFetch = window.fetch.bind(window);
		let delaySync = false, failState = false, failures = 0;
		let delayRepository = false, finishRepository;
		let holdNextState = false, finishOldState;
		window.fetch = async (path, init) => {
		  if (path === '/api/state' && holdNextState) {
		    holdNextState = false;
		    const response = await realFetch(path, init);
		    await new Promise(resolve => { finishOldState = resolve; });
		    return response;
		  }
		  if (path === '/api/state' && failState) { failures++; throw Error('刷新失败'); }
		  if (path === '/api/sync' && delayRepository)
		    await new Promise(resolve => { finishRepository = resolve; });
		  if (path !== '/api/platform-sync') return realFetch(path, init);
		  if (delaySync) await new Promise(resolve => {window.finishSync = resolve;});
		  return Response.json(['pto-center', 'pto-agent'].map(id => ({manifest: {id}, version: 'v0.2.2'})));
		};
		q('#platform-sync').click(); true`)
	d.wait(`q('#notice').textContent.includes('已登记 pto-center v0.2.2、pto-agent v0.2.2') && lastTimer.ms === 5000`)
	d.wait(`q('#notice:empty') !== null`)
	d.eval(`q('#register').click();
		const submitImport = [...document.querySelectorAll('#dialog-body button')].find(b => b.textContent === '从 GitHub 导入');
		const importInputs = [...document.querySelectorAll('#dialog-body input:not([type=file])')];
		submitImport.click(); true`)
	d.wait(`q('#dialog-notice').textContent.includes('owner/repository') && lastTimer.ms === 12000 && !!q('#notice:empty')`)
	d.eval(`const oldTimer = lastTimer.fn; importInputs[0].value = 'org/tool';
		importInputs[0].dispatchEvent(new Event('input', {bubbles:true})); submitImport.click(); true`)
	d.wait(`q('#dialog-notice').textContent.includes('40 位') && !q('#dialog-body [role=alert]')`)
	d.eval(`oldTimer(); true`)
	d.wait(`q('#dialog-notice').textContent.includes('40 位')`)
	d.wait(`q('#dialog').open && !!q('#dialog-notice:empty')`)
	d.eval(`importInputs[1].value = 'a'.repeat(40); submitImport.click(); true`)
	d.wait(`q('#dialog-notice').textContent.includes('相对路径')`)
	d.eval(`q('#dialog-notice [aria-label="关闭提示"]').click(); true`)
	d.wait(`q('#dialog').open && !!q('#dialog-notice:empty') && !!q('#notice:empty')`)

	d.eval(`q('#close').click(); failState = true; q('#sync').click(); true`)
	d.wait(`q('#dialog').open && q('#dialog-title').textContent === '仓库同步结果' &&
		q('#dialog-notice').textContent.includes('刷新失败') && !!q('#notice:empty')`)
	d.eval(`q('#close').click(); failState = false; failures = 0; delayRepository = true;
		let syncDone = false; q('#sync').onclick().then(() => { syncDone = true; }); true`)
	d.wait(`typeof finishRepository === 'function'`)
	d.eval(`q('#register').click(); const replacement = q('#dialog-body input'); finishRepository(); true`)
	d.wait(`syncDone && q('#dialog').open && replacement.isConnected && !!q('#dialog-notice:empty')`)

	d.eval(`q('#close').click(); delaySync = true; finishRepository = undefined; syncDone = false;
		Promise.all([q('#platform-sync').onclick(), q('#sync').onclick()]).then(() => { syncDone = true; });
		location.hash = 'hosts'; true`)
	d.wait(`!q('#hosts').hidden && typeof finishSync === 'function' && typeof finishRepository === 'function'`)
	d.eval(`finishSync(); finishRepository(); true`)
	d.wait(`syncDone && !q('#platform-sync').disabled && !q('#dialog').open && !!q('#notice:empty')`)
	d.eval(`failState = true; poll(); true`)
	d.wait(`q('#notice').textContent.includes('刷新失败')`)
	d.eval(`q('#notice button').click(); window.firstPollTimer = lastTimer; poll(); true`)
	d.wait(`failures === 2 && lastTimer === firstPollTimer && !!q('#notice:empty')`)
	// A superseded successful response and a failed manual refresh do not count as recovery.
	d.eval(`holdNextState = true; let oldRefreshDone = false;
		q('#refresh').onclick().then(() => { oldRefreshDone = true; }); true`)
	d.wait(`typeof finishOldState === 'function'`)
	d.eval(`q('#refresh').onclick().then(() => { q('#notice button').click(); finishOldState(); }); true`)
	d.wait(`oldRefreshDone && failures === 3 && !!q('#notice:empty')`)
	d.eval(`const manualErrorTimer = lastTimer; poll(); true`)
	d.wait(`failures === 4 && lastTimer === manualErrorTimer && !!q('#notice:empty')`)
	d.eval(`failState = false; q('#refresh').onclick().then(() => { failState = true; poll(); }); true`)
	d.wait(`failures === 5 && q('#notice').textContent.includes('刷新失败') && lastTimer !== manualErrorTimer`)
}

func TestBrowserManagedServiceInventory(t *testing.T) {
	chrome := os.Getenv("PTO_CHROME")
	if chrome == "" {
		t.Skip("set PTO_CHROME to test the managed service list")
	}
	l := newLab(t)
	first, _ := l.cliBundle("app-a", "v1", true)
	second, _ := l.cliBundle("app-b", "v1", true)
	third, _ := l.cliBundleFrom("codex-cli", "v1", true, "PyPTO-Tools/PTO-External-Tools")
	latest, _ := l.cliBundleFrom("codex-cli", "v2", true, "pypto-tools/pto-external-tools")
	if _, err := l.store.Invite("worker-2", "test"); err != nil {
		t.Fatal(err)
	}
	l.add("worker", first)
	l.until(func(s center.State) bool {
		for _, o := range s.Inventory {
			if o.Node == "worker" && o.Tool == third.Manifest.ID && o.Presence == "absent" {
				return true
			}
		}
		return false
	})
	l.run(first, "install", []string{"worker"}, nil, nil, "succeeded")
	ui := httptest.NewServer(l.svc.AdminHandler())
	defer ui.Close()
	d := startBrowser(t, chrome)
	d.call("Page.navigate", map[string]any{"url": ui.URL + "/"})
	d.submitLogin("viewer", "test-viewer")
	d.wait(`!!document.querySelector('[data-name="worker"] .node-toggle')`)
	d.eval(`document.querySelector('[data-name="worker"] .node-toggle').click();
		window.names = list => [...document.querySelectorAll(list + ' .service-name')].map(n => n.textContent).join(','); true`)
	d.wait(`names('.machine-detail .managed-list') === 'app-a,pto-agent' && !document.querySelector('[data-control="managed"]')`)
	d.eval(`document.querySelector('[data-name="worker"] [data-control="inventory"]').click(); true`)
	d.wait(`location.hash === '#hosts/worker' && !document.querySelector('#host-inventory').hidden &&
		document.querySelector('#hosts-title').textContent === 'worker · 主机详情' && document.querySelector('#host-proxy-edit').hidden`)
	d.eval(`const hostRows = () => [...document.querySelectorAll('#host-tools-table tbody tr')].map(tr => [...tr.cells].map(td => td.textContent));
		const rowOf = id => hostRows().find(cells => cells[0] === id); true`)
	d.wait(`rowOf('app-a')?.slice(1,5).join(',') === '内部工具,已安装,v1,v1' &&
		rowOf('codex-cli')?.slice(1,5).join(',') === '外部工具,未安装,—,—' && hostRows().length === 4`)
	d.eval(`document.querySelector('#host-back').click(); true`)
	d.wait(`location.hash === '#hosts' && !!document.querySelector('#matrix a[href="#hosts/worker-2"]')`)
	d.eval(`document.querySelector('#matrix a[href="#hosts/worker-2"]').click(); true`)
	d.wait(`location.hash === '#hosts/worker-2' && rowOf('app-a')?.[2] === '未接入'`)
	d.call("Page.reload", map[string]any{})
	d.wait(`document.querySelector('#hosts-title')?.textContent === 'worker-2 · 主机详情' &&
		document.querySelector('#host-tools-table tbody')?.innerText.includes('未接入')`)
	d.eval(`document.querySelector('nav a[href="#fleet"]').click(); true`)
	l.run(second, "install", []string{"worker"}, nil, nil, "succeeded")
	l.run(third, "install", []string{"worker"}, nil, nil, "succeeded")
	d.eval(`document.querySelector('#refresh').click(); true`)
	d.wait(`document.querySelector('[data-name="worker"] ul[aria-label="内部工具"]')?.innerText.includes('app-b') &&
		document.querySelector('[data-name="worker"] ul[aria-label="外部工具"]')?.innerText.includes('codex-cli') &&
		document.querySelector('[data-control="managed"]')?.textContent.includes('4 项')`)
	d.eval(`document.querySelector('[data-control="managed"]').click(); true`)
	d.wait(`document.querySelector('#dialog-title').textContent === 'worker · 已接入服务' &&
		document.querySelector('dialog ul[aria-label="内部工具"]')?.innerText.includes('pto-agent') &&
		document.querySelector('dialog ul[aria-label="外部工具"]')?.innerText.includes('codex-cli')`)
	d.eval(`document.querySelector('#close').click();
		const pick = (id, value) => { const s = document.getElementById(id); s.value = value; s.dispatchEvent(new Event('change')); };
		const groups = id => [...document.getElementById(id).querySelectorAll('optgroup')].map(g => g.label).join(',');
		pick('map-view','versions'); true`)
	d.wait(`groups('map-tool') === '内部工具,外部工具' && document.querySelector('#map-tool').length === 3`)
	d.eval(`pick('map-tool','codex-cli'); true`)
	d.wait(fmt.Sprintf(`document.querySelector('#map-release').value === %q && document.querySelector('#map-release').length === 2`, latest.Digest))
	d.eval(`pick('map-tool-category','external'); true`)
	d.wait(`groups('map-tool') === '外部工具' && document.querySelector('#map-tool').length === 1 &&
		[...document.querySelector('#map-release').options].map(o => o.text).join(',') === 'v2,v1'`)
	d.eval(fmt.Sprintf(`pick('map-release', %q); true`, third.Digest))
	d.wait(`document.querySelector('[data-name="worker"] .node-id')?.innerText.includes('已运行 v1')`)
	d.eval(`document.querySelector('nav a[href="#tools"]').click(); true`)
	d.wait(`!document.querySelector('#tools').hidden && document.querySelector('#tool-list').children.length === 3`)
	d.eval(`const row = id => document.querySelector('#tool-list [data-tool="' + id + '"]');
		const versions = id => row(id).querySelector('select');
		const active = () => document.querySelector('#tool-list input:checked')?.value;
		const codex = versions('codex-cli'); true`)
	d.wait(fmt.Sprintf(`versions('app-a').length === 1 && versions('app-b').length === 1 &&
		codex.length === 2 && codex.options[0].value === %q && codex.options[1].value === %q`, latest.Digest, third.Digest))
	d.eval(`document.querySelector('#targets [data-target="worker"]').click(); true`)
	d.wait(`document.querySelector('#targets [data-target="worker"]').checked`)
	d.eval(`codex.selectedIndex = 1; codex.dispatchEvent(new Event('change')); true`)
	d.wait(`active() === 'codex-cli' && document.querySelector('#tool-current').textContent === 'codex-cli · v1' &&
		!document.querySelector('#targets :checked')`)
	d.eval(`pick('tool-category','external'); const heldOption = codex.selectedOptions[0];
		document.querySelector('#refresh').onclick().then(() => { window.refreshed=true; }); true`)
	d.wait(`window.refreshed && document.querySelector('#tool-list').children.length === 1 &&
		versions('codex-cli').selectedOptions[0] === heldOption && heldOption.text === 'v1'`)
	d.eval(`pick('tool-category','internal'); true`)
	d.wait(`!row('codex-cli') && document.querySelector('#tool-list').children.length === 2 && active() === 'app-a'`)
	d.eval(`pick('tool-category',''); row('codex-cli').querySelector('label').click(); true`)
	d.wait(fmt.Sprintf(`active() === 'codex-cli' && versions('codex-cli').value === %q &&
		document.querySelector('#tool-current').textContent === 'codex-cli · v1'`, third.Digest))
	// New packaging revisions must not silently replace the operator's selected release.
	l.cliBundleFrom("codex-cli", "v2.0.0+pto.1", true, "pypto-tools/pto-external-tools")
	l.cliBundleFrom("codex-cli", "v2.0.0+pto.2", true, "pypto-tools/pto-external-tools")
	d.eval(`document.querySelector('#refresh').click(); true`)
	d.wait(fmt.Sprintf(`document.querySelector('#tool-list').children.length === 3 && active() === 'codex-cli' &&
		versions('codex-cli').value === %q && [...versions('codex-cli').options].map(o => o.text).join(',') === 'v2.0.0+pto.2,v2.0.0+pto.1,v2,v1'`, third.Digest))
	// An older release may predate a change of publisher. Classify each version by its own manifest.
	l.cliBundle("codex-cli", "v3", true)
	d.eval(`document.querySelector('#refresh').click(); true`)
	d.wait(`document.querySelector('#tool-list').children.length === 3 && row('codex-cli').innerText.includes('多种来源') &&
		versions('codex-cli').options[0].text === 'v3 · 内部工具' && versions('codex-cli').selectedOptions[0].text === 'v1 · 外部工具'`)
	d.eval(`pick('tool-category','internal'); true`)
	d.wait(`versions('codex-cli').length === 1 && versions('codex-cli').selectedOptions[0].text === 'v3'`)
	d.eval(`pick('tool-category','external'); true`)
	d.wait(`versions('codex-cli').length === 4 && versions('codex-cli').selectedOptions[0].text === 'v1'`)
}

func checkTopologyLinks(d *devTools) {
	d.t.Helper()
	d.eval(`window.sampleLink = async status => {
		document.querySelector('[data-status="' + status + '"]').click();
		// A viewport or media change can still schedule a ResizeObserver repaint.
		// Compare two frames of the selected layout after that repaint has landed.
		await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
		const canvas = document.querySelector('#connections'), ctx = canvas.getContext('2d');
		const hex = getComputedStyle(canvas).getPropertyValue('--link-' + status).trim();
		const rgb = [1, 3, 5].map(i => parseInt(hex.slice(i, i + 2), 16));
		const pixels = ctx.getImageData(0, 0, canvas.width, canvas.height).data;
		const hasColor = p => pixels[p + 3] > 100 && rgb.every((v, i) => Math.abs(v - pixels[p + i]) < 4);
		let colored = false;
		for (let p = 0; p < pixels.length; p += 4) { if (hasColor(p)) { colored = true; break; } }
		let cross = false;
		if (status === 'pending') {
		  const node = document.querySelector('.vertex.pending'), box = node.getBoundingClientRect();
		  const core = document.querySelector('.vertex.core').getBoundingClientRect(), map = canvas.getBoundingClientRect();
		  const scale = box.width / node.offsetWidth, ratio = canvas.width / map.width;
		  const x = (box.right <= core.left ? box.right + 9 * scale : box.left - 9 * scale) - map.left;
		  const header = node.querySelector('.node-toggle').getBoundingClientRect(), y = header.top + header.height / 2 - map.top;
		  cross = [-3, 3].every(dx => [-3, 3].every(dy =>
		    hasColor(4 * (Math.floor((y + dy * scale) * ratio) * canvas.width + Math.floor((x + dx * scale) * ratio)))));
		}
		const first = canvas.toDataURL();
		await new Promise(resolve => setTimeout(resolve, 155));
		return {colored, cross, moving: first !== canvas.toDataURL()};
	}; true`)
	check := func(status string, moving bool) {
		d.t.Helper()
		result := d.call("Runtime.evaluate", map[string]any{
			"expression": fmt.Sprintf("sampleLink(%q)", status), "awaitPromise": true, "returnByValue": true,
		})
		var sample struct {
			Result struct {
				Value struct{ Colored, Cross, Moving bool }
			}
		}
		if err := json.Unmarshal(result, &sample); err != nil || !sample.Result.Value.Colored ||
			sample.Result.Value.Moving != moving || sample.Result.Value.Cross != (status == "pending") {
			d.t.Fatalf("unexpected %s connection (moving=%v): %s", status, moving, result)
		}
	}
	check("online", true)
	check("offline", false)
	check("pending", false)
	d.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 1, "mobile": false})
	check("pending", false)
	d.call("Emulation.clearDeviceMetricsOverride", map[string]any{})
	d.call("Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{{"name": "prefers-reduced-motion", "value": "reduce"}}})
	d.wait(`matchMedia('(prefers-reduced-motion: reduce)').matches`)
	check("online", false)
	d.call("Emulation.setEmulatedMedia", map[string]any{"features": []any{}})
	d.eval(`document.querySelector('[data-status=all]').click(); true`)
}

func TestBrowserBatchConfiguration(t *testing.T) {
	chrome := os.Getenv("PTO_CHROME")
	if chrome == "" {
		t.Skip("set PTO_CHROME to a Chromium executable for interactive UI coverage")
	}
	l := newLab(t)
	v := l.bundle("v1")
	both := []string{"node-a", "node-b"}
	for _, n := range both {
		l.add(n, v)
	}
	if err := l.store.SetGroups("node-b", []string{"test"}, []string{"User"}); err != nil {
		t.Fatal(err)
	}
	l.run(v, "install", both, nil, nil, "succeeded")
	// Same store and admin UI. Only this local browser uses an HTTP loopback entry point.
	ui := httptest.NewServer(l.svc.AdminHandler())
	defer ui.Close()
	d := startBrowser(t, chrome)
	// All topology states come from the same store and real Agent sessions.
	l.stop("node-b")
	for i := 1; i <= 5; i++ {
		if _, err := l.store.Invite(fmt.Sprintf("waiting-%d", i), "pending"); err != nil {
			t.Fatal(err)
		}
	}
	// Give the disconnected Agent a deterministic last sample independently of
	// the test runner's utmp, systemd and login sessions.
	l.postStatus("node-b", `{"loggedInUsers":0,"services":[{"unit":"worker.service","active":"failed","sub":"failed"},{"unit":"ssh.service","active":"active","sub":"running"}]}`, 204)
	d.call("Page.navigate", map[string]any{"url": ui.URL + "/"})
	d.submitLogin("admin", "test-admin")
	d.wait(`document.querySelector('#vertices .online[data-name="node-a"]') &&
		document.querySelector('#vertices .offline[data-name="node-b"]') &&
		document.querySelector('#vertices .pending[data-name="waiting-5"]') &&
		document.querySelector('#map').getBoundingClientRect().bottom === innerHeight`)
	checkTopologyLinks(&d)
	d.eval(`document.querySelector('[data-name="node-b"] .node-toggle').click(); true`)
	d.wait(`document.querySelector('[data-name="node-b"] .machine-detail').innerText.includes('0 人') &&
		document.querySelector('[data-name="node-b"] .machine-detail').innerText.includes('离线快照') &&
		document.querySelector('[data-name="node-b"] .managed-list').innerText.includes('demo-service') &&
		document.querySelector('[data-name="node-b"] .managed-list').innerText.includes('运行 v1') &&
		!document.querySelector('[data-name="node-b"] .machine-detail').innerText.includes('worker.service') &&
		!document.querySelector('[data-name="node-a"] .machine-detail')`)
	d.eval(`document.querySelector('[data-name="node-b"] [data-control="services"]').click(); true`)
	d.wait(`document.querySelector('dialog').open && document.querySelectorAll('.dialog-services li').length===2 &&
		document.querySelector('.dialog-services').innerText.includes('worker.service') && document.querySelector('.dialog-services').innerText.includes('失败')`)
	d.eval(`const units=document.querySelector('#service-search'); units.value='ssh'; units.dispatchEvent(new Event('input')); true`)
	d.wait(`document.querySelectorAll('.dialog-services li').length===1 && document.querySelector('.dialog-services').textContent.includes('运行中')`)
	d.eval(`document.querySelector('#close').click(); document.querySelector('.core .node-toggle').click(); true`)
	d.wait(`document.querySelector('.core .managed-list')?.innerText.includes('pto-center') &&
		document.querySelectorAll('.core .managed-list li').length===1 &&
		document.querySelector('.core .managed-list').innerText.includes('运行 ')`)
	d.eval(`document.querySelector('.core .node-toggle').click(); document.querySelector('[data-name="waiting-5"] .node-toggle').click(); true`)
	d.wait(`document.querySelector('[data-name="waiting-5"] .machine-detail').innerText.includes('未知') &&
		document.querySelector('[data-name="waiting-5"] .machine-detail').innerText.includes('等待 Agent 接入') &&
		!document.querySelector('[data-name="waiting-5"] .managed-list') &&
		document.querySelectorAll('.vertex.expanded').length===2`)
	d.call("Page.reload", map[string]any{})
	d.wait(`document.querySelectorAll('.vertex.expanded').length===2 && !!document.querySelector('[data-name="node-b"].expanded')`)
	d.eval(`document.querySelector('[data-status="offline"]').click(); true`)
	d.wait(`document.querySelectorAll('.vertex').length===2 && !!document.querySelector('[data-name="node-b"].expanded')`)
	d.eval(`document.querySelector('[data-status="all"]').click(); const search=document.querySelector('#map-filter'); search.value='no-matching-host';
		search.dispatchEvent(new Event('input')); true`)
	d.wait(`document.querySelectorAll('.vertex').length===1 && document.querySelector('#map-count').textContent.includes('没有匹配')`)
	d.eval(`search.value='node-b'; search.dispatchEvent(new Event('input')); true`)
	d.wait(`document.querySelectorAll('.vertex').length===2 && !!document.querySelector('[data-name="node-b"] .machine-detail')`)
	d.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 1, "mobile": true})
	d.wait(`innerWidth===390 && document.documentElement.scrollWidth<=390 && document.documentElement.scrollHeight<=innerHeight &&
		document.querySelector('#map').getBoundingClientRect().bottom===innerHeight`)
	d.eval(`document.querySelector('#map-fit').click();
		const currentZoom=()=>parseInt(document.querySelector('#zoom-level').value);
		const initialZoom=currentZoom(); document.querySelector('#zoom-in').click();
		window.didZoom=currentZoom()>initialZoom; true`)
	d.wait(`window.didZoom`)
	d.eval(`document.querySelector('#map-fit').click(); document.querySelector('[data-name="node-b"] .detail-foot a').click(); true`)
	d.wait(`location.hash==='#hosts/node-b' && document.querySelector('#host-tools-table tbody')?.innerText.includes('demo-service')`)
	d.eval(`document.querySelector('#host-proxy-edit').click(); true`)
	d.wait(`document.querySelector('#dialog-title').textContent === 'node-b · 更新代理' && document.querySelector('#dialog-body input[type=url]')?.value === ''`)
	d.eval(`document.querySelector('#dialog-body input').value='http://127.0.0.1:7890'; document.querySelector('#dialog-body form').requestSubmit(); true`)
	d.wait(`!document.querySelector('dialog').open && document.querySelector('#host-proxy-value').textContent === 'http://127.0.0.1:7890'`)
	d.call("Page.reload", map[string]any{})
	d.wait(`document.querySelector('#host-proxy-value')?.textContent === 'http://127.0.0.1:7890'`)
	d.eval(`document.querySelector('#host-proxy-edit').click(); document.querySelector('#dialog-body input').value=''; document.querySelector('#dialog-body form').requestSubmit(); true`)
	d.wait(`!document.querySelector('dialog').open && document.querySelector('#host-proxy-value').textContent === '使用本机默认设置'`)
	d.eval(`document.querySelector('#host-back').click();true`)
	d.wait(`location.hash==='#hosts' && !document.querySelector('#host-directory').hidden`)
	d.eval(`document.querySelector('[aria-label="node-a 的 Agent 版本记录"]').click();true`)
	d.wait(`document.querySelector('#dialog-title').innerText==='node-a · Agent 版本记录' && document.querySelector('#dialog-body tbody')?.innerText.includes('linux/')`)
	d.eval(`document.querySelector('#close').click();true`)
	d.eval(`document.querySelector('[aria-label="编辑 node-a 的分组"]').click();true`)
	d.wait(`document.querySelector('dialog').open && !!document.querySelector('.group-editor')`)
	d.eval(`const editor=document.querySelector('.group-editor');editor.querySelector('input[value="test"]').click();
		editor.querySelector('.group-entry input').value='CI';editor.querySelector('.group-entry button').click();
		editor.querySelector('input[value="User"]').click();
		[...document.querySelectorAll('#dialog-body button')].find(b=>b.textContent==='保存分组').click();true`)
	d.wait(`!document.querySelector('dialog').open && document.querySelector('#matrix').innerText.includes('CI / User')`)
	d.eval(`[...document.querySelectorAll('#matrix .host-link')].find(b=>b.textContent==='node-a').click();true`)
	d.wait(`location.hash==='#fleet' && !!document.querySelector('[data-name="node-a"].expanded')`)
	d.call("Emulation.clearDeviceMetricsOverride", map[string]any{})
	l.start("node-b")
	l.until(func(s center.State) bool {
		for _, n := range s.Nodes {
			if n.Name == "node-b" {
				return n.Online && n.Status != nil
			}
		}
		return false
	})
	d.eval(`document.querySelector('#refresh').click();true`)
	d.wait(`!!document.querySelector('#vertices .online[data-name="node-b"]') &&
		document.querySelector('[data-name="node-a"] .node-toggle').getAttribute('aria-expanded')==='true'`)
	d.eval(`const groupToggle=(id,v)=>document.querySelector('#'+id+' input[value="'+v+'"]').click();
		groupToggle('map-groups','CI');true`)
	d.wait(`document.querySelectorAll('.vertex').length===2 && !!document.querySelector('[data-name="node-a"]')`)
	d.eval(`groupToggle('map-groups','User');true`)
	d.wait(`document.querySelectorAll('.vertex').length===3 && !!document.querySelector('[data-name="node-b"]')`)
	d.eval(`groupToggle('map-groups','CI');true`)
	d.wait(`document.querySelectorAll('.vertex').length===3 && !!document.querySelector('[data-name="node-a"]')`)
	d.eval(`const view=document.querySelector('#map-view');
		const switchView=v=>{view.value=v;view.dispatchEvent(new Event('change'))};
		switchView('versions');true`)
	d.wait(`document.querySelector('[data-name="node-a"] .node-id').innerText.includes('已运行 v1') &&
		document.querySelector('#view-summary').textContent.includes('2 台')`)
	d.eval(`switchView('rollouts');document.querySelector('#round-new').click();true`)
	d.wait(fmt.Sprintf(`document.querySelector('dialog').open && document.querySelectorAll('#dialog-body select').length === 4 &&
		document.querySelectorAll('#dialog-body select')[0].value === 'demo-service' &&
		document.querySelectorAll('#dialog-body select')[1].value === %q`, v.Digest))
	d.eval(`const dialogBtn=prefix=>[...document.querySelectorAll('#dialog-body button')].find(b=>b.textContent.startsWith(prefix));
		dialogBtn('预览第一批').click();true`)
	d.wait(`document.querySelector('#dialog-title').textContent==='确认第一批更新' &&
		document.querySelector('#dialog-body').innerText.includes('共用')`)
	d.eval(`dialogBtn('确认发布第一批').click();true`)
	l.until(func(s center.State) bool {
		for _, task := range s.Tasks {
			if len(s.Rollouts) == 1 && task.Node == "node-a" && task.Action == "update" && task.State == "skipped" {
				return true
			}
		}
		return false
	})
	d.eval(`document.querySelector('#refresh').click();true`)
	d.wait(`document.querySelector('#view-summary').innerText.includes('第一批 1/1') &&
		document.querySelector('#round-remaining').innerText.includes('1 台')`)
	d.eval(`document.querySelector('[data-name="node-a"] [data-control="receipt"]').click();true`)
	d.wait(`document.querySelector('#dialog-title').textContent==='node-a · 更新任务' &&
		document.querySelector('.receipt-fields').innerText.includes('原始回执') &&
		/[a-f0-9]{64}/.test(document.querySelector('.receipt-fields').innerText)`)
	d.eval(`document.querySelector('#close').click();document.querySelector('#round-remaining').click();true`)
	d.wait(`document.querySelector('#dialog-body').innerText.includes('已计入第一批') && !!dialogBtn('预览第二批')`)
	d.eval(`dialogBtn('预览第二批').click();true`)
	d.wait(`document.querySelector('#dialog-title').textContent==='确认第二批更新' &&
		[...document.querySelectorAll('#dialog-body tbody tr')].filter(tr=>tr.cells[2].textContent==='本次发布').map(tr=>tr.cells[0].textContent).join(',')==='node-b'`)
	d.eval(`dialogBtn('确认发布第二批').click();true`)
	l.until(func(s center.State) bool {
		for _, task := range s.Tasks {
			if task.Node == "node-b" && task.Action == "update" && task.State == "skipped" {
				return true
			}
		}
		return false
	})
	d.eval(`document.querySelector('#refresh').click();true`)
	d.wait(`document.querySelector('#view-summary').innerText.includes('第二批 1/1')`)
	d.call("Page.navigate", map[string]any{"url": ui.URL + "/#tools"})
	d.wait("document.querySelectorAll('#actions button').length > 0")
	d.eval(`[...document.querySelectorAll('#actions button')].find(b=>b.textContent==='下发配置').click();
		document.querySelector('#target-groups input[value="CI"]').click(); document.querySelector('#all').click();
		document.querySelector('#target-groups input[value="User"]').click(); true`)
	d.eval(`(()=>{const i=document.querySelector('input[aria-label="最大并发数"]');i.value='9';i.dispatchEvent(new Event('input'));document.querySelector('#all').click();return true})()`)
	d.wait(`document.querySelector('input[aria-label="最大并发数"]').value === '9'`)
	d.eval(`const targetFilter=document.querySelector('#filter'); targetFilter.value='node-a';targetFilter.dispatchEvent(new Event('input'));true`)
	d.wait(`document.querySelector('#selection-summary').textContent.includes('1 台在筛选外')`)
	d.eval(`targetFilter.value='';targetFilter.dispatchEvent(new Event('input'));true`)
	d.eval(`document.querySelector('#preview').click();true`)
	d.wait(`document.querySelector('dialog').open && document.querySelector('#dialog-body').innerText.includes('4 → 9') &&
		[...document.querySelectorAll('#dialog-body tbody tr')].map(row=>row.cells[0].textContent).sort().join(',')==='node-a,node-b'`)
	d.eval("document.querySelector('#dialog-body .primary').click(); true")
	d.wait("location.hash === '#history'")
	l.until(func(s center.State) bool {
		for _, n := range both {
			found := false
			for _, o := range s.Inventory {
				if o.Node == n && fmt.Sprint(o.Config["maxConcurrent"]) == "9" {
					found = true
				}
			}
			if !found {
				return false
			}
		}
		return true
	})
	d.eval("location.hash='tools'; true")
	// Hold one response until a different action has obtained its own preview.
	d.eval(`window.realFetch = window.fetch; window.fetch = async (...args) => {
	  const response = await window.realFetch(...args);
	  if (args[0] === '/api/preview') {
	    window.fetch = window.realFetch;
	    await new Promise(resolve => window.releasePreview = resolve);
	  }
	  return response;
	}; const previewButton=document.querySelector('#preview'), originalClick=previewButton.onclick;
	previewButton.onclick=function(event) {
	  this.onclick=originalClick;
	  return originalClick.call(this,event).finally(() => window.oldPreviewFinished=true);
	}; previewButton.click();true`)
	d.wait("typeof window.releasePreview === 'function'")
	d.eval(`[...document.querySelectorAll('#actions button')].find(b=>b.textContent==='查看采样窗口').click();document.querySelector('#all').click();
	  const param = document.querySelector('#inputs input[type=number]');param.value='3';param.dispatchEvent(new Event('input'));
	  document.querySelector('#preview').click();true`)
	d.wait("document.querySelector('dialog').open && document.querySelector('#dialog-body').innerText.includes('\x22days\x22:3')")
	d.eval("window.releasePreview();true")
	d.wait("window.oldPreviewFinished && document.querySelector('#dialog-title').textContent.includes('查看采样窗口') && document.querySelector('#dialog-body').innerText.includes('days')")
	d.eval("document.querySelector('#dialog-body .primary').click(); true")
	l.until(func(s center.State) bool {
		count := 0
		for _, r := range s.Tasks {
			if r.Action == "custom.sample" && r.State == "succeeded" {
				count++
			}
		}
		return count == 2
	})
	d.eval(`location.hash='tools'; const filter=document.querySelector('#filter'); filter.value='node-a';filter.dispatchEvent(new Event('input'));true`)
	if err := l.store.Revoke("node-b"); err != nil {
		t.Fatal(err)
	}
	d.eval("document.querySelector('#refresh').click();true")
	d.wait("!state.nodes.find(n => n.name === 'node-b').enrolled")
	d.eval("document.querySelector('#preview').click();true")
	d.wait(`document.querySelector('dialog').open && document.querySelector('#dialog-body').innerText.includes('node-a') && !document.querySelector('#dialog-body').innerText.includes('node-b')`)
	// Exercise the navigation controls with deterministic multi-page HTTP responses.
	d.eval(`document.querySelector('#close').click(); location.hash='history'; true`)
	d.wait(`!document.querySelector('#history').hidden`)
	d.eval(`Object.defineProperty(document,'hidden',{configurable:true,value:true});
	const historyRow=state.tasks[0];
	const testPage=(seq)=>({tasks:[{...historyRow,seq,node:'history-'+seq}],moreTasks:true});
	Object.assign(state,testPage(301)); renderHistory();
	window.historyCalls=0; window.fetch=async (...args)=>{
	  if (!String(args[0]).startsWith('/api/history?')) return window.realFetch(...args);
	  window.historyCalls++;
	  if(window.historyCalls===1) throw Error('history fixture unavailable');
	  if(window.historyCalls===4) await new Promise(resolve=>window.finishNewer=resolve);
	  const cursor=Number(String(args[0]).split('=').pop());
	  return new Response(JSON.stringify(testPage(cursor-100)));
	};
	document.querySelector('#older').click();true`)
	d.wait(`document.querySelector('#notice').textContent.includes('history fixture unavailable') &&
		!document.querySelector('#older').disabled && document.querySelector('#newer').disabled`)
	d.eval("document.querySelector('#older').click();true")
	d.wait("document.querySelector('#history-table').innerText.includes('history-201')")
	d.eval("document.querySelector('#older').click();true")
	d.wait("document.querySelector('#history-table').innerText.includes('history-101')")
	d.eval("document.querySelector('#newer').click();true")
	d.wait("typeof window.finishNewer==='function' && document.querySelector('#older').disabled && document.querySelector('#newer').disabled")
	d.eval("document.querySelector('#older').click();window.finishNewer();true")
	d.wait("window.historyCalls===4 && document.querySelector('#history-table').innerText.includes('history-201') && !document.querySelector('#older').disabled")

	l.cliBundle("demo-info", "v1", true)
	l.cliBundle("demo-info", "v2", true)
	d.eval(`window.fetch=window.realFetch;delete document.hidden;location.hash='hosts';document.querySelector('#refresh').click();true`)
	d.wait(`state.tools.some(t=>t.manifest.id==='demo-info') && !!document.querySelector('button[aria-label="在 node-a 上运行工作流"]')`)
	d.eval(`document.querySelector('button[aria-label="在 node-a 上运行工作流"]').click();true`)
	d.wait(`location.hash==='#workflows' && !document.querySelector('#wf-new').hidden`)
	d.eval(`document.querySelector('#wf-new').click();document.querySelector('#wf-name').value='向服务器配置';
	  const wfButton=text=>[...document.querySelectorAll('#dialog-body button')].find(b=>b.textContent===text);
	  const stepSelects=i=>document.querySelectorAll('.wf-edit-row')[i].querySelectorAll('select');
	  const setStep=(i,id)=>{const s=stepSelects(i)[0];s.value=id;s.dispatchEvent(new Event('change'));};
	  setStep(0,'demo-info');stepSelects(0)[1].selectedIndex=1;stepSelects(0)[1].dispatchEvent(new Event('change'));
	  wfButton('添加步骤').click();setStep(1,'demo-service');
	  const wfField=document.querySelector('.wf-step-config input[aria-label="最大并发数"]');
	  wfField.value='12';wfField.dispatchEvent(new Event('input'));
	  document.querySelectorAll('.wf-edit-row')[1].querySelector('button').click();wfButton('保存模板').click();true`)
	d.wait(`!document.querySelector('dialog').open && document.querySelector('#wf-steps li')?.textContent.startsWith('demo-service') &&
	  document.querySelector('#wf-steps').innerText.includes('最大并发数 = 12') &&
	  document.querySelector('#wf-targets input[value="node-a"]')?.checked && !document.querySelector('#wf-start').disabled`)
	// If the POST reached the center but the browser lost its response, retry the same run.
	d.eval(`window.fetch=async (...args)=>{const response=await window.realFetch(...args);
	  if (args[0]==='/api/workflow-run' && args[1]?.method==='POST') {
	    window.fetch=window.realFetch;throw Error('workflow response lost');
	  } return response;};
	  document.querySelector('#wf-start').click();true`)
	d.wait(`document.querySelector('#notice').innerText.includes('workflow response lost') && !document.querySelector('#wf-start').disabled`)
	d.eval(`document.querySelector('#wf-start').click();true`)
	d.wait(`document.querySelector('#wf-run').value.length===64 && document.querySelector('#wf-start').disabled`)
	var catalog center.WorkflowCatalog
	if code := l.request("viewer", "GET", "/api/workflows", nil, &catalog); code != 200 || len(catalog.Runs) != 1 {
		t.Fatal(code, catalog)
	}
	l.waitWorkflow(catalog.Runs[0].ID, "node-a", "skipped", "succeeded", "succeeded")
	d.eval(`document.querySelector('#refresh').click();true`)
	d.wait(`document.querySelector('#wf-progress').innerText.includes('2/2 步已核实') && document.querySelector('#wf-results').innerText.includes('配置已生效')`)
	d.wait(`[...document.querySelectorAll('#wf-results .install-phases')].some(list =>
	  ['环境检查', '执行安装', '安装验收'].every(phase => [...list.children].some(row =>
	    row.textContent.includes(phase) && row.querySelector('.badge').textContent === '成功')))`)
	d.eval(`document.querySelector('#wf-edit').click();true`)
	d.wait(`stepSelects(0)[0].value === 'demo-service' && stepSelects(0)[1].length === 1 &&
	  stepSelects(1)[0].value === 'demo-info' && stepSelects(1)[1].length === 2 && stepSelects(1)[1].selectedOptions[0].text === 'v1' &&
	  document.querySelector('.wf-step-config input[aria-label="最大并发数"]').value==='12' &&
	  document.querySelector('.wf-step-config input[aria-label="最大并发数"]').closest('.field').querySelector('input[type=checkbox]').checked`)

	// A real preflight failure remains visible after a fresh load of both views.
	blocked, _ := l.cliBundle("preflight-check", "v1", true)
	if err := os.MkdirAll(filepath.Join(l.agents["node-a"].Dir, "tools", blocked.Manifest.ID, "program"), 0700); err != nil {
		t.Fatal(err)
	}
	var single center.Workflow
	if code := l.request("admin", "POST", "/api/workflows", center.WorkflowDefinition{Name: "环境检查", Bundles: []string{blocked.Digest}}, &single); code != 200 {
		t.Fatal(code)
	}
	run := center.WorkflowStart{RequestID: center.Token(), Workflow: single.ID, Revision: single.Revision, Nodes: []string{"node-a"}}
	if code := l.request("admin", "POST", "/api/workflow-run", run, nil); code != 200 {
		t.Fatal(code)
	}
	failed := l.waitWorkflow(run.RequestID, "node-a", "failed")
	d.call("Page.reload", map[string]any{})
	d.wait(`document.querySelector('#wf-results .install-phases code')?.textContent === 'install_path_conflict' &&
	  [...document.querySelectorAll('#wf-results .install-phases .badge')].map(b=>b.textContent).join('/') === '失败/未执行/未执行'`)
	d.eval(`location.hash='history';true`)
	selector := fmt.Sprintf("#history-table details[data-id='%s']", failed.Receipts[0].Task)
	d.wait(fmt.Sprintf(`!!document.querySelector(%q)`, selector))
	d.eval(fmt.Sprintf(`document.querySelector(%q).open=true;true`, selector))
	d.wait(fmt.Sprintf(`document.querySelector(%q).innerText.includes('安装入口已被占用')`, selector+" .install-phases"))
}
