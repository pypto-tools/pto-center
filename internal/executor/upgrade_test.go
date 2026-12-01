package executor

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestInterruptedExecutorUpgrade(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "ready.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	ready := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(p.ExecutorVersionHeader, "v1")
		w.WriteHeader(http.StatusNoContent)
	})}
	go ready.Serve(ln)
	defer ready.Close()
	for _, scenario := range []string{"partial-switch", "receipt-committed", "damaged-backup"} {
		t.Run(scenario, func(t *testing.T) {
			base := t.TempDir()
			stops := 0
			server := &Server{journal: t.TempDir(), host: Host{Systemctl: func(ctx context.Context, args ...string) error {
				if args[0] == "stop" {
					stops++
				}
				return nil
			}}}
			open := func() *Updater {
				u, err := NewUpdater(server, base, filepath.Join(base, "units"), socket)
				if err != nil {
					t.Fatal(err)
				}
				return u
			}
			write := func(path string, data []byte, mode os.FileMode) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, mode); err != nil {
					t.Fatal(err)
				}
			}
			u := open()
			files := u.files()
			old, next := map[string][]byte{}, map[string][]byte{}
			digests := map[string]string{"pto-executor-updater": p.Hash([]byte("bootstrap"))}
			for _, file := range files[:len(files)-1] {
				name := filepath.Base(file.path)
				old[name], next[name] = []byte("old "+name), []byte("new "+name)
				digests[name] = p.Hash(old[name])
				write(file.path, old[name], file.mode)
			}
			manifest := files[len(files)-1]
			targetDigests := maps.Clone(digests)
			for name, data := range next {
				targetDigests[name] = p.Hash(data)
			}
			old["executor-installed.json"], _ = json.Marshal(digests)
			write(manifest.path, old["executor-installed.json"], manifest.mode)
			worker := files[0].path
			write(worker, []byte("locally modified"), 0755)
			if err := u.snapshot(files, next); err == nil {
				t.Fatal("overwrote a locally managed file")
			}
			write(worker, old["pto-executor"], 0755)
			if err := u.snapshot(files, next); err != nil {
				t.Fatal(err)
			}
			intent := upgradeIntent{ID: p.Hash([]byte("id")), Hash: p.Hash([]byte("task")), Previous: "v1", Target: "v2"}
			raw, _ := json.Marshal(intent)
			marker := filepath.Join(u.state, "pending.json")
			write(marker, raw, 0600)
			write(worker, next["pto-executor"], 0755)
			expected := old
			expectedStops, status := 1, "failed"
			if scenario == "receipt-committed" {
				for _, file := range files {
					write(file.path, next[filepath.Base(file.path)], file.mode)
				}
				raw, _ = json.Marshal(receipt{Hash: intent.Hash, Result: p.Result{Status: "succeeded"}})
				write(filepath.Join(u.state, intent.ID+".json"), raw, 0600)
				expectedStops, status, expected = 0, "succeeded", next
			}
			if scenario == "damaged-backup" {
				backup := filepath.Join(u.state, "previous", "pto-executor")
				write(backup, []byte("damaged"), 0600)
				if err := open().Recover(context.Background()); err == nil || stops != 0 {
					t.Fatal("attempted an unverified restore", err, stops)
				}
				if _, err := os.Stat(marker); err != nil {
					t.Fatal("lost recovery intent", err)
				}
				write(backup, old["pto-executor"], 0600)
			}
			for i := 0; i < 2; i++ {
				u = open()
				if err := u.Recover(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			result, err := u.prior(intent.ID, intent.Hash)
			if stops != expectedStops || err != nil || result == nil || result.Status != status {
				t.Fatal("wrong recovery result", stops, result, err)
			}
			if status == "failed" && !strings.Contains(result.Summary, "已恢复 v1") {
				t.Fatal(result)
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("recovery not finalized", err)
			}
			for _, file := range files {
				data, err := os.ReadFile(file.path)
				if err != nil || string(data) != string(expected[filepath.Base(file.path)]) {
					t.Fatal("unexpected recovered file", file.path, err)
				}
			}
			if scenario == "receipt-committed" {
				raw, err := os.ReadFile(manifest.path)
				var actual map[string]string
				if err != nil || json.Unmarshal(raw, &actual) != nil || !maps.Equal(actual, targetDigests) {
					t.Fatalf("unexpected installed digests after recovery: %v (%v)", actual, err)
				}
			}
		})
	}
}
