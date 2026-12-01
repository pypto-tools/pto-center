package center

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestUpdateProxyDispatchSnapshot(t *testing.T) {
	s, err := Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Invite("worker"); err != nil {
		t.Fatal(err)
	}
	queue := func(tool string) p.Task {
		t.Helper()
		task := p.Task{ID: Token(), Node: "worker", Tool: tool, Action: "probe"}
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := enqueue(tx, task, "inventory"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return task
	}
	next := func(supports bool) p.Task {
		t.Helper()
		task, err := s.nextForAgent(context.Background(), "worker", dispatchPeer{publishers: true, proxy: supports})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	const first, second p.UpdateProxy = "http://one:7890", "http://two:3128"
	original := queue("app")
	if err := s.setUpdateProxy("worker", "", first, 1); err != nil {
		t.Fatal(err)
	}
	sent := next(true)
	if sent.ID != original.ID || sent.UpdateProxy != first {
		t.Fatal(sent)
	}
	if err := s.setUpdateProxy("worker", first, second, 1); err != nil {
		t.Fatal(err)
	}
	if replay := next(true); replay.Fingerprint() != sent.Fingerprint() {
		t.Fatal("changed retry", replay)
	}
	// A reconnect to legacy code must not silently run the proxied task.
	if _, err := s.nextForAgent(context.Background(), "worker", dispatchPeer{publishers: true}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	legacy := queue("app")
	if _, err := s.nextForAgent(context.Background(), "worker", dispatchPeer{publishers: true}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	for id, want := range map[string]string{sent.ID: "unknown", legacy.ID: "failed"} {
		var state, summary string
		if err := s.db.QueryRow("SELECT state,json_extract(result,'$.summary') FROM tasks WHERE id=?", id).Scan(&state, &summary); err != nil || state != want || !strings.Contains(summary, "更新代理") {
			t.Fatal(id, state, summary, err)
		}
	}
	if err := s.setUpdateProxy("worker", second, "", 1); err != nil {
		t.Fatal(err)
	}
	direct := queue("app")
	if task := next(false); task.ID != direct.ID || task.UpdateProxy != "" {
		t.Fatal(task)
	}
}
