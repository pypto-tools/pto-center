package tests_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pypto-tools/pto-center/internal/center"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

const testProxyPath = "/api/test-node-update-proxy"

// Exercise genuine HTTPS CONNECT requests from the Agent. The local proxy
// answers at the tunnel boundary so none of the tests need public Internet.
func diagnosticProxy(t *testing.T, connected chan<- string, release <-chan struct{}) *httptest.Server {
	t.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Header.Get("Authorization") != "" || r.Header.Get("X-PTO-Node") != "" {
			t.Errorf("unexpected diagnostic request %s %s", r.Method, r.Host)
		}
		if connected != nil {
			connected <- r.Host
		}
		if release != nil {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		switch r.Host {
		case "github.com:443":
			w.WriteHeader(http.StatusForbidden)
		case "www.google.com:443":
			w.WriteHeader(http.StatusProxyAuthRequired)
		case "registry.npmjs.org:443":
			w.WriteHeader(http.StatusBadGateway)
		default:
			t.Errorf("unexpected destination %s", r.Host)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(proxy.Close)
	return proxy
}

func TestNodeProxyCheckWhileServingTasks(t *testing.T) {
	l := newLab(t)
	tool := l.bundle("v1")
	l.add("node-a", tool)
	l.add("node-b", tool)
	started, release := make(chan string, 3), make(chan struct{})
	proxy := diagnosticProxy(t, started, release)
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	in := map[string]string{"name": "node-a", "proxy": proxy.URL}
	if code := l.request("viewer", "POST", testProxyPath, in, nil); code != 403 {
		t.Fatal(code)
	}
	if code := l.request("admin", "POST", testProxyPath, map[string]string{"name": "node-a", "proxy": "bad"}, nil); code != 400 {
		t.Fatal(code)
	}
	if code := l.request("admin", "POST", testProxyPath, map[string]string{"name": "node-a", "proxy": proxy.URL, "target": "http://invalid"}, nil); code != 400 {
		t.Fatal(code)
	}
	type response struct {
		code int
		body []byte
	}
	result := make(chan response, 1)
	go func() {
		code, body := l.requestBody("admin", "POST", testProxyPath, in)
		result <- response{code, body}
	}()
	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		select {
		case host := <-started:
			seen[host] = true
		case <-time.After(4 * time.Second):
			t.Fatal("Agent did not start the three checks concurrently")
		}
	}
	if len(seen) != 3 {
		t.Fatal(seen)
	}
	if code := l.request("admin", "POST", testProxyPath, in, nil); code != 409 {
		t.Fatal("duplicate check", code)
	}
	other := diagnosticProxy(t, nil, nil)
	if code := l.request("admin", "POST", testProxyPath, map[string]string{"name": "node-b", "proxy": other.URL}, nil); code != 200 {
		t.Fatal("blocked unrelated node", code)
	}
	l.run(tool, "probe", []string{"node-a"}, nil, nil, "succeeded")
	select {
	case <-result:
		t.Fatal("diagnostic timed out while running an ordinary task")
	default:
	}
	unblock.Do(func() { close(release) })
	select {
	case res := <-result:
		var sites []p.ProxySiteResult
		if res.code != 200 || json.Unmarshal(res.body, &sites) != nil || !(p.ProxyCheckReport{Sites: sites}).ValidSites() {
			t.Fatalf("%d %s", res.code, res.body)
		}
		if sites[0].HTTPStatus != 403 || sites[1].HTTPStatus != 407 || sites[2].HTTPStatus != 502 || !strings.Contains(sites[1].Problem, "身份验证") {
			t.Fatal(sites)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("missing diagnostic reply")
	}
	state, err := l.store.State()
	if err != nil || state.Nodes[0].UpdateProxy != "" || state.Nodes[1].UpdateProxy != "" {
		t.Fatal("test saved a draft", state.Nodes, err)
	}
	l.stop("node-a")
	if code := l.request("admin", "POST", testProxyPath, in, nil); code != 409 {
		t.Fatal("offline node", code)
	}
}

func TestProxyCheckConnectionLifetime(t *testing.T) {
	l := newLab(t)
	const node = "session"
	key := center.Token()
	invite, err := l.store.Invite(node)
	if err != nil {
		t.Fatal(err)
	}
	if err = l.store.Enroll(node, invite, key); err != nil {
		t.Fatal(err)
	}
	dial := websocket.Dialer{TLSClientConfig: l.nodes.Client().Transport.(*http.Transport).TLSClientConfig}
	h := http.Header{"Authorization": {"Bearer " + key}, "X-Pto-Node": {node}}
	connect := func() *websocket.Conn {
		t.Helper()
		conn, _, err := dial.Dial("wss"+strings.TrimPrefix(l.nodes.URL, "https")+"/connect", h)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	h.Set(p.UpdateProxyHeader, "1")
	old := connect()
	l.until(func(s center.State) bool { return s.Nodes[0].Online && s.Nodes[0].CanProxy })
	in := map[string]string{"name": node, "proxy": ""}
	if code, body := l.requestBody("admin", "POST", testProxyPath, in); code != 409 || !strings.Contains(string(body), "升级 Agent") {
		t.Fatal(code, string(body))
	}
	old.Close()
	l.until(func(s center.State) bool { return !s.Nodes[0].Online && !s.Nodes[0].CanProxy })
	h.Del(p.UpdateProxyHeader)
	h.Set(p.ProxyCheckHeader, "1")
	conn := connect()
	l.until(func(s center.State) bool { return s.Nodes[0].Online && !s.Nodes[0].CanProxy })
	status := make(chan int, 1)
	go func() { status <- l.request("admin", "POST", testProxyPath, in, nil) }()
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var command p.NodeCommand
	if err := conn.ReadJSON(&command); err != nil || command.ProxyCheck == nil || command.Task != nil {
		t.Fatal(command, err)
	}
	conn.Close()
	select {
	case code := <-status:
		if code != 503 {
			t.Fatal(code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("disconnect left the request pending")
	}
}

func TestBrowserProxyConnectivity(t *testing.T) {
	chrome := os.Getenv("PTO_CHROME")
	if chrome == "" {
		t.Skip("set PTO_CHROME to test the node's proxy diagnostic")
	}
	l := newLab(t)
	l.add("diagnostic", l.bundle("v1"))
	proxy := diagnosticProxy(t, nil, nil)
	if code := l.request("admin", "POST", "/api/node-update-proxy", map[string]string{"name": "diagnostic", "expected": "", "proxy": proxy.URL}, nil); code != 204 {
		t.Fatal(code)
	}
	ui := httptest.NewServer(l.svc.AdminHandler())
	defer ui.Close()
	d := startBrowser(t, chrome)
	d.call("Page.navigate", map[string]any{"url": ui.URL + "/#hosts/diagnostic"})
	d.submitLogin("admin", "test-admin")
	d.wait(`document.querySelector('#host-proxy-test')?.offsetWidth > 0`)
	d.eval(`document.querySelector('#host-proxy-test').click(); true`)
	d.wait(`document.querySelector('.proxy-check-results tbody')?.rows.length === 3 &&
		document.querySelector('.proxy-check-results').innerText.includes('0/3 个站点可达') &&
		document.querySelector('.proxy-check-results').innerText.includes('Google') &&
		document.querySelector('.proxy-check-results').innerText.includes('HTTP 407') &&
		document.querySelector('.proxy-check-results').innerText.includes('ms')`)
	d.eval(`const address = document.querySelector('.host-proxy-form input'); address.value = address.value + '/';
		address.dispatchEvent(new Event('input')); true`)
	d.wait(`!document.querySelector('.proxy-check-results table')`)
	d.eval(`document.querySelector('.host-proxy-form button[type=button]').click(); true`)
	d.wait(`document.querySelector('.proxy-check-results tbody')?.rows.length === 3`)
	d.eval(`document.querySelector('#close').click(); true`)
	saved, _ := json.Marshal(proxy.URL)
	d.wait(`document.querySelector('#host-proxy-value').textContent === ` + string(saved))
}
