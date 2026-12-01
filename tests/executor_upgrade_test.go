package tests_test

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pypto-tools/pto-center/internal/agent"
	"github.com/pypto-tools/pto-center/internal/center"
	"github.com/pypto-tools/pto-center/internal/executor"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func executorUnits(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	units := map[string][]byte{}
	for _, name := range p.ExecutorUnitNames() {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		units[name] = data
	}
	return units
}

func (l *lab) executorRelease(version string, image []byte, units map[string][]byte) p.Tool {
	l.t.Helper()
	r, err := p.NewExecutorRelease(version, [][]byte{image}, units)
	if err != nil {
		l.t.Fatal(err)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		l.t.Fatal(err)
	}
	var tool p.Tool
	if code, body := l.requestBody("admin", "POST", "/api/register", p.Bundle{Release: r, Signature: ed25519.Sign(l.priv, raw)}); code != 201 {
		l.t.Fatal(code, string(body))
	} else if err = json.Unmarshal(body, &tool); err != nil {
		l.t.Fatal(err)
	}
	return tool
}

func TestExecutorWebUpgrade(t *testing.T) {
	l := newLab(t)
	dir := t.TempDir()
	base, unitDir := filepath.Join(dir, "agent"), filepath.Join(dir, "systemd")
	workerSocket, updaterSocket := filepath.Join(dir, "worker.sock"), filepath.Join(dir, "update.sock")
	worker := filepath.Join(base, "app", "pto-executor")
	digests := map[string]string{}
	write := func(path string, data []byte, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
		digests[filepath.Base(path)] = p.Hash(data)
	}
	build := func(version string) []byte {
		t.Helper()
		dst := filepath.Join(dir, version)
		cmd := exec.Command("go", "build", "-buildvcs=false", "-ldflags", "-s -w -X github.com/pypto-tools/pto-center/internal/buildversion.Release="+version, "-o", dst, "../cmd/pto-executor")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		b, err := os.ReadFile(dst)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	first, next := build("v1"), build("v2")
	write(worker, first, 0755)
	units := executorUnits(t, "../deploy")
	for name, data := range units {
		write(filepath.Join(unitDir, name), data, 0644)
	}
	bootstrap := filepath.Join(base, "app", "pto-executor-updater")
	write(bootstrap, first, 0755)
	manifest, _ := json.Marshal(digests)
	write(filepath.Join(base, "config", "executor-installed.json"), manifest, 0600)
	v1 := l.executorRelease("v1", first, units)
	units["pto-executor.service"] = append(units["pto-executor.service"], []byte("\n# candidate unit\n")...)
	v2 := l.executorRelease("v2", next, units)
	wrong := l.executorRelease("v3", next, units)
	var stops atomic.Int32
	var interruptRestore atomic.Bool
	var workerMu sync.Mutex
	var workerHTTP *http.Server
	var closed bool
	// This isolated system manager starts a Unix endpoint with the version
	// reported by the installed executable. The disposable VM test uses systemctl.
	manager := func(ctx context.Context, args ...string) error {
		workerMu.Lock()
		defer workerMu.Unlock()
		if closed {
			return http.ErrServerClosed
		}
		switch args[0] {
		case "stop":
			if stops.Load() == 2 && interruptRestore.CompareAndSwap(true, false) {
				return errors.New("interrupted system manager connection")
			}
			stops.Add(1)
			if workerHTTP != nil {
				return workerHTTP.Close()
			}
		case "start":
			out, err := exec.CommandContext(ctx, worker, "--version").Output()
			if err != nil {
				return err
			}
			version := strings.TrimSpace(string(out))
			ln, err := net.Listen("unix", workerSocket)
			if err != nil {
				return err
			}
			workerHTTP = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/ready" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set(p.ExecutorVersionHeader, version)
				w.WriteHeader(http.StatusNoContent)
			})}
			go workerHTTP.Serve(ln)
		}
		return nil
	}
	if err := manager(context.Background(), "start"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		workerMu.Lock()
		defer workerMu.Unlock()
		closed = true
		workerHTTP.Close()
	})
	roots := x509.NewCertPool()
	roots.AddCert(l.nodes.Certificate())
	tlsConfig := &tls.Config{RootCAs: roots}
	const name = "canary"
	host := executor.Host{Directory: filepath.Join(dir, "managed"), Systemctl: manager}
	server, err := executor.New(name, l.nodes.URL, tlsConfig, l.priv.Public().(ed25519.PublicKey), filepath.Join(dir, "ledger"), host)
	if err != nil {
		t.Fatal(err)
	}
	updater, err := executor.NewUpdater(server, base, unitDir, workerSocket)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", updaterSocket)
	if err != nil {
		t.Fatal(err)
	}
	// Withhold the first response and redeliver the exact request while
	// Center still owns a dispatched task. The durable receipt must win.
	var dropped atomic.Bool
	rootHTTP := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first := httptest.NewRecorder()
		updater.ServeHTTP(first, r)
		var result p.Result
		if json.Unmarshal(first.Body.Bytes(), &result) == nil && result.Status == "unknown" {
			select {
			case <-updater.RestartNeeded():
				// The next delivery must recover from the persisted transaction.
				w.Write(first.Body.Bytes())
			default:
				t.Error("interrupted recovery did not signal a restart")
				http.Error(w, "recovery was not scheduled", 500)
			}
			return
		}
		if dropped.CompareAndSwap(false, true) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
			return
		}
		again := httptest.NewRecorder()
		updater.ServeHTTP(again, r)
		if first.Code != again.Code || first.Body.String() != again.Body.String() {
			t.Error("replaying an executor task returned a different receipt")
			http.Error(w, "inconsistent replay", 500)
			return
		}
		w.WriteHeader(again.Code)
		w.Write(again.Body.Bytes())
	})}
	go rootHTTP.Serve(ln)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rootHTTP.Shutdown(ctx); err != nil {
			rootHTTP.Close()
			t.Errorf("drain updater before closing worker: %v", err)
		}
	})
	invite, err := l.store.Invite(name, "CI")
	if err != nil {
		t.Fatal(err)
	}
	l.agents[name] = agent.Agent{Name: name, Dir: t.TempDir(), Base: l.nodes.URL, Invite: invite, Key: l.priv.Public().(ed25519.PublicKey), TLS: tlsConfig, ExecutorSocket: workerSocket, UpdaterSocket: updaterSocket}
	l.start(name)
	l.until(func(s center.State) bool {
		for _, o := range s.Inventory {
			if o.Node == name && o.Tool == p.ExecutorTool && o.Running == "v1" {
				return true
			}
		}
		return false
	})
	target := []string{name}
	if code := l.request("viewer", "POST", "/api/preview", center.Selection{Bundle: v2.Digest, Action: "update", Nodes: target}, nil); code == 200 {
		t.Fatal("viewer could upgrade root executor")
	}
	legacyInvite, err := l.store.Invite("legacy", "User")
	if err != nil {
		t.Fatal(err)
	}
	if err = l.store.Enroll("legacy", legacyInvite, center.Token()); err != nil {
		t.Fatal(err)
	}
	if code := l.request("admin", "POST", "/api/preview", center.Selection{Bundle: v2.Digest, Action: "update", Nodes: []string{"legacy"}}, nil); code == 200 {
		t.Fatal("legacy accepted")
	}
	var plan center.Plan
	if code := l.request("admin", "POST", "/api/rollout-preview", center.RolloutRequest{Bundle: v2.Digest, First: "CI", Next: "User"}, &plan); code != 200 || len(plan.Tasks) != 1 {
		t.Fatal(code, plan)
	}
	l.publish("admin", plan)
	l.wait(plan, "succeeded")
	var round center.Rollout
	if l.request("viewer", "GET", "/api/rollout?id="+plan.ID, nil, &round) != 200 || !round.FirstReady {
		t.Fatal("missing rollout proof", round)
	}
	assertFile := func(path string, want []byte) {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil || p.Hash(b) != p.Hash(want) {
			t.Fatalf("unexpected %s: %v", path, err)
		}
	}
	assertFile(worker, next)
	assertFile(filepath.Join(unitDir, "pto-executor.service"), units["pto-executor.service"])
	if stops.Load() != 1 {
		t.Fatal("replay repeated switch", stops.Load())
	}
	l.run(v2, "update", target, nil, nil, "skipped")
	wrongAction := center.Selection{Bundle: v1.Digest, Action: "update", Nodes: target}
	if code := l.request("admin", "POST", "/api/preview", wrongAction, nil); code == 200 {
		t.Fatal("accepted upgrade to lower version")
	}
	interruptRestore.Store(true)
	result := l.run(wrong, "update", target, nil, nil, "failed")
	if !strings.Contains(result[0].Result.Summary, "已恢复 v2") {
		t.Fatal(result[0].Result)
	}
	assertFile(worker, next)
	if chrome := os.Getenv("PTO_CHROME"); chrome != "" {
		ui := httptest.NewServer(l.svc.AdminHandler())
		defer ui.Close()
		d := startBrowser(t, chrome)
		d.call("Page.navigate", map[string]any{"url": ui.URL + "/#hosts/" + name})
		d.submitLogin("admin", "test-admin")
		d.wait(`document.querySelector('#host-component-versions')?.innerText.includes('执行器 · v2')`)
		d.eval(fmt.Sprintf(`const pick=document.querySelector('#host-executor-target');pick.value=%q;pick.dispatchEvent(new Event('change'));true`, v1.Digest))
		d.wait(`document.querySelector('#host-executor-upgrade').disabled && !document.querySelector('#host-executor-rollback').disabled`)
		d.eval(`document.querySelector('#host-executor-rollback').click();true`)
		d.wait(`document.querySelector('#dialog').open && document.querySelector('#dialog-title').innerText.includes('回退执行器')`)
		d.eval(`document.querySelector('#dialog .dialog-actions .primary').click();true`)
		l.until(func(s center.State) bool {
			for _, o := range s.Inventory {
				if o.Tool == p.ExecutorTool && o.Running == "v1" {
					return true
				}
			}
			return false
		})
	} else {
		l.run(v1, "rollback", target, nil, nil, "succeeded")
	}
	assertFile(worker, first)
	assertFile(bootstrap, first)
	if stops.Load() != 4 {
		t.Fatal("unexpected mutations", stops.Load())
	}
}
