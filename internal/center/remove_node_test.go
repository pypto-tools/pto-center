package center

import (
	"context"
	"errors"
	"testing"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestRemoveNodeTransactionAndDispatchIdentity(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	register := func(s *Store) string {
		t.Helper()
		invite, err := s.Invite("host", "CI", "User")
		if err != nil {
			t.Fatal(err)
		}
		key := Token()
		if err := s.Enroll("host", invite, key); err != nil {
			t.Fatal(err)
		}
		return key
	}
	oldKey := register(s)
	if _, err := s.db.Exec(`INSERT INTO installed_versions VALUES('host','app','v1');
		INSERT INTO config_baselines VALUES('host','app',1,'{}');
		CREATE TRIGGER fail_delete BEFORE DELETE ON nodes BEGIN SELECT RAISE(ABORT,'interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.removeNode("host", 1); err == nil || !s.Auth("host", oldKey) {
		t.Fatal("partial removal", err)
	}
	count := func(want int) {
		t.Helper()
		var count int
		if err := s.db.QueryRow(`SELECT (SELECT count(*) FROM installed_versions WHERE node='host')
			+ (SELECT count(*) FROM config_baselines WHERE node='host')
			+ (SELECT count(*) FROM node_extra_groups WHERE node='host')`).Scan(&count); err != nil || count != want {
			t.Fatal("unexpected registration data", count, err)
		}
	}
	count(3)
	if _, err := s.db.Exec("DROP TRIGGER fail_delete"); err != nil {
		t.Fatal(err)
	}
	if err := s.removeNode("host", 1); err != nil {
		t.Fatal(err)
	}
	count(0)
	// A restart and a fresh registration must preserve the identity boundary.
	reopened, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	newKey := register(reopened)
	task := p.Task{ID: Token(), Node: "host", Tool: "app", Action: "probe"}
	tx, err := reopened.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := enqueue(tx, task, "inventory"); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, stale := range []dispatchPeer{
		{registration: 1, credentialHash: p.Hash([]byte(oldKey))},
		{registration: 1, credentialHash: p.Hash([]byte(newKey))},
		{registration: 2, credentialHash: p.Hash([]byte(oldKey))},
	} {
		if _, err := reopened.nextForAgent(context.Background(), "host", stale); !errors.Is(err, errNodeReplaced) {
			t.Fatal("stale peer claimed work", err)
		}
	}
	newPeer := dispatchPeer{registration: 2, credentialHash: p.Hash([]byte(newKey))}
	if got, err := reopened.nextForAgent(context.Background(), "host", newPeer); err != nil || got.ID != task.ID {
		t.Fatal("new peer lost its task", got, err)
	}
	if err := reopened.Revoke("host"); err != nil {
		t.Fatal(err)
	}
	if err := reopened.removeNode("host", 2); err != nil {
		t.Fatal(err)
	}
	invite, err := reopened.Invite("host")
	if err != nil {
		t.Fatal(err)
	}
	for _, retired := range []string{oldKey, newKey} {
		if reopened.Enroll("host", invite, retired) == nil {
			t.Fatal("retired credential reused in a later registration")
		}
	}
	if err := reopened.Enroll("host", invite, Token()); err != nil {
		t.Fatal(err)
	}
}
