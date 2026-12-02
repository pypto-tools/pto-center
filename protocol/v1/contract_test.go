package protocol_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"os"
	"testing"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestManifestAndSignature(t *testing.T) {
	raw, err := os.ReadFile("../../examples/demo/pto-tool.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema p.Values
	cfg, err := os.ReadFile("../../examples/demo/config.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(cfg, &schema); err != nil {
		t.Fatal(err)
	}
	base := p.Release{Manifest: raw, Version: "v1", Schema: schema, Adapter: []byte("example")}
	tool, err := base.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	action, ok := tool.Manifest.Action("custom.sample")
	if !ok || p.Validate(action.Input, p.Values{"days": 3}) != nil || p.Validate(action.Input, p.Values{}) == nil || p.Validate(action.Input, p.Values{"days": "3"}) == nil || p.Validate(action.Input, p.Values{"days": 3, "extra": true}) == nil {
		t.Fatal("referenced action schema did not enforce its field, required list and closure")
	}
	tests := map[string]func(map[string]any){
		"unknown field":                      func(m map[string]any) { m["exec"] = "unused" },
		"unknown protocol":                   func(m map[string]any) { m["apiVersion"] = "v2" },
		"duplicate action":                   func(m map[string]any) { a := m["actions"].([]any); m["actions"] = append(a, a[0]) },
		"outside checkout":                   func(m map[string]any) { m["adapter"] = "../adapter" },
		"partial config support":             func(m map[string]any) { m["capabilities"] = []string{"probe", "apply-config"} },
		"privileged probe":                   func(m map[string]any) { m["systemActions"] = map[string]string{"probe": "native-maintenance"} },
		"privileged read-only custom action": func(m map[string]any) { m["systemActions"] = map[string]string{"custom.sample": "restart-native"} },
		"incorrect system operation":         func(m map[string]any) { m["systemActions"] = map[string]string{"install": "restart"} },
		"deploy needs a payload":             func(m map[string]any) { m["systemActions"] = map[string]string{"install": "deploy"} },
		"closed wrapper rejects referenced fields": func(m map[string]any) {
			actions := m["actions"].([]any)
			input := actions[1].(map[string]any)["inputSchema"].(map[string]any)
			input["type"] = "object"
			input["additionalProperties"] = false
		},
	}
	for name, edit := range tests {
		t.Run(name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatal(err)
			}
			edit(m)
			r := base
			r.Manifest, _ = json.Marshal(m)
			if _, err := r.Inspect(); err == nil {
				t.Fatal("accepted invalid manifest")
			}
		})
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	data, _ := json.Marshal(base)
	bundle := p.Bundle{Release: base, Signature: ed25519.Sign(priv, data)}
	if _, err := bundle.Verify(pub); err != nil {
		t.Fatal(err)
	}
	bundle.Release.Version = "v2"
	if _, err := bundle.Verify(pub); err == nil {
		t.Fatal("accepted modified version")
	}
}

func TestSignedMaintenanceDeclaration(t *testing.T) {
	for _, tc := range []struct {
		name, action, path, program, release, software string
		valid                                          bool
	}{
		{"ordinary version", "install", "bin/maint", "program", "v1.2.0", "", true},
		{"packaging revision", "install", "bin/maint", "program", "v1.2.0+pto.1", "v1.2.0", true},
		{"missing program", "install", "bin/maint", "", "v1.2.0", "", false},
		{"missing path", "install", "", "program", "v1.2.0", "", false},
		{"undeclared program", "", "", "program", "v1.2.0", "", false},
		{"orphan path", "", "maint", "", "v1.2.0", "", false},
		{"outside checkout", "install", "../maint", "program", "v1.2.0", "", false},
		{"privileged read", "probe", "maint", "program", "v1.2.0", "", false},
		{"unrelated upstream", "install", "maint", "program", "v1.2.0+pto.1", "v1.3.0", false},
		{"unversioned revision", "install", "maint", "program", "v1.2.0", "v1.2.0", false},
		{"invalid revision", "install", "maint", "program", "v1.2.0+.", "v1.2.0", false},
		{"invalid upstream semver", "install", "maint", "program", "v1+pto.1", "v1", false},
		{"revision without signed program", "", "", "", "v1.2.0+pto.1", "v1.2.0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := p.Manifest{APIVersion: "pto-center/v1", ID: "cli", Source: p.Source{Type: "git", Repository: "org/tools"},
				Adapter: "adapter", Capabilities: []string{"probe", "install"}, MaintenanceProgram: tc.path, SoftwareVersion: tc.software}
			if tc.action != "" {
				m.SystemActions = map[string]string{tc.action: p.SignedMaintenance}
			}
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			r := p.Release{Manifest: raw, Version: tc.release, Adapter: []byte("probe"), MaintenanceProgram: []byte(tc.program)}
			tool, err := r.Inspect()
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v: %v", tc.valid, err)
			}
			if tc.valid && (tool.Version != tc.release || tool.TargetVersion() != "v1.2.0") {
				t.Fatalf("bundle %q, installed %q", tool.Version, tool.TargetVersion())
			}
		})
	}
}
