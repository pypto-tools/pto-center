package center

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestOfficialPlatformSync(t *testing.T) {
	for _, version := range []string{"v0.3.2", "v0.4.0"} {
		t.Run(version, func(t *testing.T) { verifyPlatformSync(t, version, version != "v0.3.2") })
	}
}

func verifyPlatformSync(t *testing.T, version string, withExecutor bool) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.TempDir(), pub)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	svc := New(s, "admin", "viewer")
	svc.GitHubToken = "api-only"
	build := func(tool string, pack func(string, [][]byte) (p.Release, error)) []byte {
		t.Helper()
		path := filepath.Join(t.TempDir(), tool)
		cmd := exec.Command("go", "build", "-ldflags", "-s -w -X github.com/pypto-tools/pto-center/internal/buildversion.Release="+version, "-o", path, "../../cmd/"+tool)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build: %s %v", out, err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		r, err := pack(version, [][]byte{b})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(r)
		raw, err = json.Marshal(p.Bundle{Release: r, Signature: ed25519.Sign(key, raw)})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	first, second := build(p.CenterTool, p.NewCenterRelease), build(p.AgentTool, p.NewAgentRelease)
	var third []byte
	assets := []githubAsset{{ID: 1, Name: p.CenterTool + "-" + version + ".json"}, {ID: 2, Name: p.AgentTool + "-" + version + ".json"}}
	if withExecutor {
		units := map[string][]byte{}
		for _, name := range p.ExecutorUnitNames() {
			units[name], err = os.ReadFile(filepath.Join("../../deploy", name))
			if err != nil {
				t.Fatal(err)
			}
		}
		third = build(p.ExecutorTool, func(v string, images [][]byte) (p.Release, error) { return p.NewExecutorRelease(v, images, units) })
	}
	valid := false
	svc.GitHubTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
		res := &http.Response{StatusCode: 200, Header: http.Header{}}
		var b []byte
		switch r.URL.Path {
		case "/repos/pypto-tools/pto-center/releases/latest":
			b, _ = json.Marshal(map[string]any{"tag_name": version, "assets": assets})
		case "/repos/pypto-tools/pto-center/releases/assets/1":
			res.StatusCode = 302
			res.Header.Set("Location", "https://release-assets.githubusercontent.com/first")
		case "/first":
			if r.Header.Get("Authorization") != "" {
				t.Fatal("credential forwarded to asset host")
			}
			b = first
		case "/repos/pypto-tools/pto-center/releases/assets/2":
			if valid || withExecutor {
				b = second
			}
		case "/repos/pypto-tools/pto-center/releases/assets/3":
			if valid {
				b = third
			} else {
				b = second // Valid platform signature, wrong component.
			}
		default:
			t.Fatal(r.URL)
		}
		res.Body = io.NopCloser(bytes.NewReader(b))
		return res, nil
	})
	assertRejected := func() {
		t.Helper()
		if _, err := svc.syncPlatformRelease(context.Background()); err == nil {
			t.Fatal("incomplete or incorrect release accepted")
		}
		var count int
		if err := s.db.QueryRow("SELECT count(*) FROM bundles").Scan(&count); err != nil || count != 0 {
			t.Fatal("partially registered release", count, err)
		}
	}
	assertRejected()
	if withExecutor {
		assets = append(assets, githubAsset{ID: 3, Name: p.ExecutorTool + "-" + version + ".json"})
		assertRejected()
	}
	valid = true
	for i := 0; i < 2; i++ {
		tools, err := svc.syncPlatformRelease(context.Background())
		if err != nil || len(tools) != len(assets) || tools[0].Manifest.ID != p.CenterTool || tools[1].Manifest.ID != p.AgentTool ||
			withExecutor && tools[2].Manifest.ID != p.ExecutorTool {
			t.Fatal(tools, err)
		}
	}
	info, err := svc.centerUpdateInfo()
	if err != nil || len(info.Releases) != 1 || info.Last != nil {
		t.Fatal("sync should only register", info, err)
	}
}
