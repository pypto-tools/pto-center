package agent

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestProxiedSystemTaskRequiresCompatibleExecutor(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "executor.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	old := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/ready" {
			t.Errorf("forwarded a proxied task to a legacy executor: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	go old.Serve(listener)
	defer old.Close()
	a := Agent{ExecutorSocket: socket}
	result := a.systemStep(context.Background(), p.Task{ID: strings.Repeat("a", 64), UpdateProxy: "http://proxy:7890"}, "unused")
	if result.Status != "failed" || !strings.Contains(result.Summary, "升级本机 root 执行器") {
		t.Fatal(result)
	}
}
