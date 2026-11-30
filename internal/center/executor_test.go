package center

import (
	"crypto/ed25519"
	"encoding/json"
	"testing"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestExecutorCapabilityRefreshWithoutReconnecting(t *testing.T) {
	s, err := Open(t.TempDir(), make(ed25519.PublicKey, ed25519.PublicKeySize))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	invite, err := s.Invite("node")
	if err != nil {
		t.Fatal(err)
	}
	key := Token()
	if err = s.Enroll("node", invite, key); err != nil {
		t.Fatal(err)
	}
	inv := p.AgentInventory("v2", "linux/arm64", true)
	if err = s.recordAgentConnection("node", key, &inv); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		version, header string
		want            bool
	}{
		{"v2", "1", true}, {"v1", "0", true}, {"", "", true}, {"v2", "0", false},
	} {
		if err = s.saveHostStatus("node", key, p.HostStatus{}, tc.version, tc.header); err != nil {
			t.Fatal(err)
		}
		var raw []byte
		if err = s.db.QueryRow("SELECT raw FROM inventory WHERE node=? AND tool=?", "node", p.AgentTool).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var current p.Inventory
		if json.Unmarshal(raw, &current) != nil || current.Executor != tc.want || current.Running != "v2" {
			t.Fatalf("%+v: %s", tc, raw)
		}
	}
}

func TestExecutorGrantFollowsTheSignedActionContract(t *testing.T) {
	store := Store{key: []byte("platform-key")}
	tool := p.Tool{Manifest: p.Manifest{ID: "queue", Source: p.Source{Repository: "org/queue"}, Actions: []p.Action{{ID: "custom.drain", Effect: "change"}},
		SystemActions: map[string]string{"custom.drain": "restart-native", "apply-config": "native-maintenance"}, Capabilities: []string{"apply-config"}, ConfigSchemaVersion: 1},
		Schema: p.Values{"title": "settings"}, Version: "v1", Digest: "one"}
	scope := func() string { return store.grantScope(tool, "custom.drain") }
	original := scope()
	tool.Version, tool.Digest = "v2", "two"
	if original == "" || scope() != original {
		t.Fatal("normal update lost authorization")
	}
	tool.Manifest.SystemActions["custom.drain"] = "reload-native"
	if scope() == original {
		t.Fatal("different operation retained authorization")
	}
	tool.Manifest.SystemActions["custom.drain"] = "restart-native"
	tool.Manifest.Actions[0].Input = p.ClosedInput()
	if scope() == original {
		t.Fatal("different input contract retained authorization")
	}
	tool.Manifest.Actions[0].Input = nil
	tool.Publisher = &p.ToolPublisher{PublicKey: []byte("other-key")}
	if scope() == original {
		t.Fatal("new publisher retained authorization")
	}
	config := store.grantScope(tool, "apply-config")
	tool.Schema["title"] = "new settings"
	if config == store.grantScope(tool, "apply-config") {
		t.Fatal("native configuration retained authorization after schema change")
	}
}
