package center

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestMigrateIndependentPublisherKeys(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite3", filepath.Join(dir, "center.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	key, _, _ := ed25519.GenerateKey(rand.Reader)
	_, err = db.Exec(`CREATE TABLE tool_publishers(tool TEXT PRIMARY KEY,repo TEXT NOT NULL,key BLOB NOT NULL UNIQUE,
		state TEXT NOT NULL DEFAULT 'pending',checked INTEGER NOT NULL DEFAULT 0,message TEXT NOT NULL DEFAULT '',
		version TEXT NOT NULL DEFAULT '',digest TEXT NOT NULL DEFAULT '',asset_hash TEXT NOT NULL DEFAULT '');
		INSERT INTO tool_publishers VALUES('legacy','org/tools',?,'verified',123,'message','v2','bundle-hash','asset-hash')`, key)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	root, _, _ := ed25519.GenerateKey(rand.Reader)
	for i := 0; i < 2; i++ {
		s, err := Open(dir, root)
		if err != nil {
			t.Fatal(err)
		}
		list, err := s.publishers()
		if err != nil || len(list) != 1 {
			t.Fatal(list, err)
		}
		k := list[0]
		if k.Tool != "legacy" || k.Repository != "org/tools" || k.Fingerprint != p.Hash(key) || k.RepositoryKey ||
			k.Checked != 123 || k.Message != "message" || k.State != "verified" || k.Version != "v2" ||
			k.Digest != "bundle-hash" || k.assetHash != "asset-hash" || k.catalogCommit != "" {
			t.Fatalf("migration changed legacy trust or state: %+v", k)
		}
		other := p.ToolPublisher{Tool: "other", Repository: k.Repository, PublicKey: key}
		if _, err = s.setPublisher(other, "", true); err == nil {
			t.Fatal("legacy key was implicitly shared")
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRepositoryPublisherScopeAndRotation(t *testing.T) {
	root, _, _ := ed25519.GenerateKey(rand.Reader)
	key, priv, _ := ed25519.GenerateKey(rand.Reader)
	next, rotated, _ := ed25519.GenerateKey(rand.Reader)
	s, err := Open(t.TempDir(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const repo = "owner/shared"
	first := p.ToolPublisher{Tool: "first", Repository: repo, PublicKey: key}
	second := p.ToolPublisher{Tool: "second", Repository: "Owner/Shared", PublicKey: key}
	k, err := s.setPublisher(first, "", true)
	if err != nil || !k.RepositoryKey {
		t.Fatal(k, err)
	}
	for _, bad := range []struct {
		binding  p.ToolPublisher
		expected string
		shared   bool
	}{
		{first, k.Fingerprint, false},
		{second, "", false},
		{p.ToolPublisher{Tool: "other", Repository: "owner/other", PublicKey: key}, "", true},
		{p.ToolPublisher{Tool: p.AgentTool, Repository: repo, PublicKey: key}, "", true},
		{p.ToolPublisher{Tool: "platform-key", Repository: repo, PublicKey: root}, "", true},
	} {
		if _, err := s.setPublisher(bad.binding, bad.expected, bad.shared); err == nil {
			t.Fatalf("accepted conflicting binding for %s", bad.binding.Tool)
		}
	}
	b, err := s.setPublisher(second, "", true)
	if err != nil || b.Repository != repo || b.Fingerprint != k.Fingerprint {
		t.Fatal(b, err)
	}
	for _, fixture := range [][]byte{toolFixture(t, priv, "third", repo, "v1"), toolFixture(t, priv, "second", "owner/other", "v1")} {
		if _, err = s.Register(fixture); err == nil {
			t.Fatal("registered a package outside the explicitly bound identities")
		}
	}
	old := toolFixture(t, priv, "first", repo, "v1")
	if _, err = s.Register(old); err != nil {
		t.Fatal(err)
	}
	first.PublicKey = next
	if _, err = s.setPublisher(first, k.Fingerprint, true); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Register(toolFixture(t, priv, "first", repo, "v2")); err == nil {
		t.Fatal("a sibling binding authorized the retired key")
	}
	for _, fixture := range [][]byte{old, toolFixture(t, rotated, "first", repo, "v2"), toolFixture(t, priv, "second", repo, "v7")} {
		if _, err = s.Register(fixture); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPublisherCatalogPinnedToToolAndRevision(t *testing.T) {
	root, _, _ := ed25519.GenerateKey(rand.Reader)
	key, priv, _ := ed25519.GenerateKey(rand.Reader)
	s, err := Open(t.TempDir(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const repo = "org/tools"
	a := p.ToolPublisher{Tool: "alpha", Repository: repo, PublicKey: key}
	b := p.ToolPublisher{Tool: "beta", Repository: repo, PublicKey: key}
	for _, k := range []p.ToolPublisher{a, b} {
		if _, err = s.setPublisher(k, "", true); err != nil {
			t.Fatal(err)
		}
	}
	svc := New(s, "admin", "viewer")
	revision := strings.Repeat("a", 40)
	asset := toolFixture(t, priv, "alpha", repo, "v1.2.0")
	downloads := 0
	var rotate bool
	svc.GitHubTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
		var body []byte
		switch r.URL.Path {
		case "/repos/org/tools/commits":
			if r.URL.Query().Get("path") != "catalog/alpha.json" {
				t.Fatal("incorrect catalog lookup", r.URL)
			}
			body = []byte(`[{"sha":"` + revision + `"}]`)
		case "/repos/org/tools/contents/catalog/alpha.json":
			if r.URL.Query().Get("ref") != revision || r.Header.Get("Accept") != "application/vnd.github.raw+json" {
				t.Fatal("unversioned catalog read", r.URL)
			}
			downloads++
			body = asset
			if rotate {
				next, _, _ := ed25519.GenerateKey(rand.Reader)
				replacement := a
				replacement.PublicKey = next
				if _, err := s.setPublisher(replacement, p.Hash(key), true); err != nil {
					t.Fatal(err)
				}
			}
		default:
			t.Fatal("unexpected request", r.URL)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})
	check := func(force bool, want string) PublisherInfo {
		t.Helper()
		k, err := svc.checkPublisher(context.Background(), "alpha", force)
		if err != nil || k.State != want {
			t.Fatal(k, err)
		}
		return k
	}
	good := check(false, "verified")
	if good.Version != "v1.2.0" || good.catalogCommit != revision || good.assetHash != p.Hash(asset) {
		t.Fatal(good)
	}
	check(false, "verified")
	if downloads != 1 {
		t.Fatal("redownloaded a verified immutable file")
	}
	// A rolled-back Center can update these fields without mentioning catalog_commit.
	for _, column := range []string{"version", "digest", "asset_hash"} {
		before := downloads
		if _, err = s.db.Exec("UPDATE tool_publishers SET " + column + "='older-release' WHERE tool='alpha'"); err != nil {
			t.Fatal(err)
		}
		got := check(false, "verified")
		if downloads != before+1 || got.Version != good.Version || got.Digest != good.Digest ||
			got.assetHash != good.assetHash || got.catalogCommit != revision {
			t.Fatalf("stale catalog after an old Center changed %s: %+v", column, got)
		}
		check(false, "verified")
		if downloads != before+1 {
			t.Fatalf("cache hit after repairing %s re-downloaded the catalog", column)
		}
	}
	revision = strings.Repeat("b", 40)
	asset = toolFixture(t, priv, "beta", repo, "v9")
	if bad := check(false, "failed"); bad.Digest != good.Digest || bad.catalogCommit != good.catalogCommit || bad.Message == "" {
		t.Fatal("sibling catalog changed last verified state", bad)
	}
	state, err := s.State()
	if err != nil || len(state.Tools) != 1 {
		t.Fatal("sibling bundle registered through the wrong catalog", err)
	}
	asset = toolFixture(t, priv, "alpha", repo, "v2.0.0")
	if k := check(false, "verified"); k.Version != "v2.0.0" || k.catalogCommit != revision {
		t.Fatal(k)
	}
	rotate = true
	if _, err = svc.checkPublisher(context.Background(), "alpha", true); !errors.Is(err, errPublisherChanged) {
		t.Fatal("stale catalog verification after key rotation", err)
	}
}

func TestCachedPublisherCheckDoesNotVerifyRotatedKey(t *testing.T) {
	for _, channel := range []string{"catalog", "release"} {
		t.Run(channel, func(t *testing.T) {
			shared := channel == "catalog"
			root, _, _ := ed25519.GenerateKey(rand.Reader)
			key, _, _ := ed25519.GenerateKey(rand.Reader)
			replacement, _, _ := ed25519.GenerateKey(rand.Reader)
			s, err := Open(t.TempDir(), root)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			binding := p.ToolPublisher{Tool: "tool", Repository: "org/tools", PublicKey: key}
			initial, err := s.setPublisher(binding, "", shared)
			if err != nil {
				t.Fatal(err)
			}
			revision := strings.Repeat("a", 40)
			snapshotCommit := ""
			if shared {
				snapshotCommit = revision
			}
			if _, err = s.db.Exec(`UPDATE tool_publishers SET state='verified',version='v1',digest='bundle',
				asset_hash='hash',catalog_commit=? WHERE tool='tool'`, snapshotCommit); err != nil {
				t.Fatal(err)
			}
			svc := New(s, "admin", "viewer")
			svc.GitHubTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
				next := binding
				next.PublicKey = replacement
				middle, err := s.setPublisher(next, initial.Fingerprint, shared)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = s.setPublisher(binding, middle.Fingerprint, shared); err != nil {
					t.Fatal(err)
				}
				var data string
				switch r.URL.Path {
				case "/repos/org/tools/commits":
					data = `[{"sha":"` + revision + `"}]`
				case "/repos/org/tools/releases/latest":
					data = `{"tag_name":"v1","assets":[{"name":"tool-v1.json","id":1,"digest":"sha256:hash"}]}`
				default:
					t.Fatal("unexpected GitHub request", r.URL)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(data))}, nil
			})
			if _, err = svc.checkPublisher(context.Background(), binding.Tool, false); !errors.Is(err, errPublisherChanged) {
				t.Fatal("stale cache hit", err)
			}
			keys, err := s.publishers()
			if err != nil || len(keys) != 1 || keys[0].State != "pending" || keys[0].Version != "" || keys[0].Checked != 0 {
				t.Fatal("stale check overwrote the new binding", keys, err)
			}
		})
	}
}

func toolFixture(t *testing.T, key ed25519.PrivateKey, id, repo, version string) []byte {
	t.Helper()
	manifest, err := json.Marshal(p.Manifest{APIVersion: "pto-center/v1", ID: id, Source: p.Source{Type: "git", Repository: repo}, Adapter: "adapter", Capabilities: []string{"probe"}})
	if err != nil {
		t.Fatal(err)
	}
	release := p.Release{Version: version, Manifest: manifest, Adapter: []byte("#!/bin/sh\nexit 0\n")}
	content, err := json.Marshal(release)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(p.Bundle{Release: release, Signature: ed25519.Sign(key, content)})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestToolPublisherScopeRotationAndLegacy(t *testing.T) {
	root, rootKey, _ := ed25519.GenerateKey(rand.Reader)
	s, err := Open(t.TempDir(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	key, first, _ := ed25519.GenerateKey(rand.Reader)
	next, second, _ := ed25519.GenerateKey(rand.Reader)
	const tool, repo = "worker", "org/worker"
	sign := func(key ed25519.PrivateKey, version string) []byte { return toolFixture(t, key, tool, repo, version) }
	legacy := sign(rootKey, "v1")
	if _, err = s.Register(legacy); err != nil {
		t.Fatal(err)
	}
	binding := p.ToolPublisher{Tool: tool, Repository: repo, PublicKey: key}
	k, err := s.setPublisher(binding, "", false)
	if err != nil || k.State != "pending" {
		t.Fatal(k.State, err)
	}
	if _, err = s.setPublisher(binding, "", false); err != nil {
		t.Fatal("lost response retry", err)
	}
	for _, bad := range []p.ToolPublisher{
		{Tool: p.AgentTool, Repository: repo, PublicKey: next}, {Tool: p.CenterTool, Repository: repo, PublicKey: next},
		{Tool: "other", Repository: repo, PublicKey: key}, {Tool: "other", Repository: repo, PublicKey: root},
		{Tool: "other", Repository: "org/../../example", PublicKey: next},
	} {
		if _, err = s.setPublisher(bad, "", false); err == nil {
			t.Fatal("accepted invalid publisher", bad.Tool)
		}
	}
	if _, err = s.Register(legacy); err != nil {
		t.Fatal("legacy rollback bundle", err)
	}
	for _, bad := range [][]byte{sign(rootKey, "v2"), toolFixture(t, first, tool, "other/worker", "v2"),
		toolFixture(t, first, "other", repo, "v2"), toolFixture(t, first, p.AgentTool, repo, "v2"), toolFixture(t, first, p.CenterTool, repo, "v2")} {
		if _, err = s.Register(bad); err == nil {
			t.Fatal("accepted a package outside its signing identity")
		}
	}
	firstRelease := sign(first, "v2")
	v2, err := s.Register(firstRelease)
	if err != nil || !samePublisher(v2.Publisher, &binding) {
		t.Fatal("v2", err)
	}
	nextBinding := p.ToolPublisher{Tool: tool, Repository: repo, PublicKey: next}
	if _, err = s.setPublisher(nextBinding, "", false); !errors.Is(err, errPublisherChanged) {
		t.Fatal("rotation without fingerprint", err)
	}
	newKey, err := s.setPublisher(nextBinding, k.Fingerprint, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.setPublisher(nextBinding, k.Fingerprint, false); err != nil {
		t.Fatal("rotation retry", err)
	}
	if _, err = s.setPublisher(binding, k.Fingerprint, false); !errors.Is(err, errPublisherChanged) {
		t.Fatal("stale rotation", err)
	}
	if _, err = s.Register(sign(first, "v3")); err == nil {
		t.Fatal("retired key signed new version")
	}
	old, err := s.Register(firstRelease)
	if err != nil || !samePublisher(old.Publisher, &binding) {
		t.Fatal("previous signed release unavailable", err)
	}
	if _, err = s.registerChecked(sign(second, "v2"), nil, nil, &publisherCheck{ToolPublisher: nextBinding, tag: "v2"}); err == nil {
		t.Fatal("re-signed an immutable release")
	}
	if _, err = s.registerChecked(sign(second, "v3"), nil, nil, &publisherCheck{ToolPublisher: binding, tag: "v3"}); err == nil {
		t.Fatal("stale check registered a new release")
	}
	if _, err = s.registerChecked(sign(second, "v3"), nil, nil, &publisherCheck{ToolPublisher: nextBinding, tag: "v9"}); err == nil {
		t.Fatal("accepted mismatched tag")
	}
	if _, err = s.registerChecked(sign(second, "v3"), nil, nil, &publisherCheck{ToolPublisher: nextBinding, tag: "v3"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("INSERT INTO nodes(name,invitation,credential) VALUES('old-agent','','enrolled')"); err != nil {
		t.Fatal(err)
	}
	signed, err := s.Register(sign(second, "v4"))
	if err != nil || !bytes.Equal(signed.Publisher.PublicKey, newKey.PublicKey) {
		t.Fatal(err)
	}
	if _, err = s.nextForAgent(context.Background(), "old-agent", dispatchPeer{}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("sent a repo-signed task to a legacy Agent", err)
	}
	var state, summary string
	if err = s.db.QueryRow("SELECT state,json_extract(result,'$.summary') FROM tasks WHERE node='old-agent'").Scan(&state, &summary); err != nil || state != "failed" || !strings.Contains(summary, "升级 Agent") {
		t.Fatal(state, summary, err)
	}
}

func TestPublisherReleaseStatusAndConcurrentRotation(t *testing.T) {
	root, _, _ := ed25519.GenerateKey(rand.Reader)
	key, priv, _ := ed25519.GenerateKey(rand.Reader)
	replacement, _, _ := ed25519.GenerateKey(rand.Reader)
	dir := t.TempDir()
	s, err := Open(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	svc := New(s, "admin", "viewer")
	binding := p.ToolPublisher{Tool: "tool", Repository: "owner/tool", PublicKey: key}
	info, err := s.setPublisher(binding, "", false)
	if err != nil {
		t.Fatal(err)
	}
	asset := toolFixture(t, priv, "tool", "owner/tool", "v1")
	valid, rotate := true, false
	count := 0
	svc.GitHubToken = "read-only-test-token"
	svc.GitHubTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
		res := &http.Response{StatusCode: 200, Header: http.Header{}}
		var b []byte
		switch r.URL.Path {
		case "/repos/owner/tool/releases/latest":
			b = []byte(`{"tag_name":"v1","assets":[{"id":1,"name":"tool-v1.json","digest":"sha256:` + p.Hash(asset) + `"}]}`)
		case "/repos/owner/tool/releases/assets/1":
			res.StatusCode = 302
			res.Header.Set("Location", "https://release-assets.githubusercontent.com/signed-tool")
		case "/signed-tool":
			if r.Header.Get("Authorization") != "" {
				t.Fatal("forwarded token")
			}
			count++
			b = asset
			if !valid {
				b = []byte("damaged")
			}
			if rotate {
				next := binding
				next.PublicKey = replacement
				if _, err := s.setPublisher(next, info.Fingerprint, false); err != nil {
					t.Fatal(err)
				}
			}
		default:
			t.Fatal(r.URL.Path)
		}
		res.Body = io.NopCloser(bytes.NewReader(b))
		return res, nil
	})
	check := func(force bool, want string) PublisherInfo {
		t.Helper()
		k, err := svc.checkPublisher(context.Background(), "tool", force)
		if err != nil || k.State != want || k.Checked == 0 {
			t.Fatal("check", want, k.State, k.Message, err)
		}
		return k
	}
	verified := check(true, "verified")
	check(false, "verified")
	if count != 1 {
		t.Fatal("background check redownloaded identical verified bytes")
	}
	valid = false
	failed := check(true, "failed")
	if failed.Digest != verified.Digest || failed.Version != "v1" || failed.Message == "" {
		t.Fatal("lost last verified version")
	}
	valid = true
	rotate = true
	if _, err = svc.checkPublisher(context.Background(), "tool", true); !errors.Is(err, errPublisherChanged) {
		t.Fatal("stale verification after rotation", err)
	}
	reopened, err := Open(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	keys, err := reopened.publishers()
	if err != nil || len(keys) != 1 || keys[0].State != "pending" || keys[0].Digest != "" || !bytes.Equal(keys[0].PublicKey, replacement) {
		t.Fatal("stale status or persistence failure", err)
	}
}
