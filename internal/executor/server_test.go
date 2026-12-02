package executor

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func TestAuthenticatedTaskReplayAndIndependentVerification(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	r := p.Release{Manifest: json.RawMessage(`{"apiVersion":"pto-center/v1","id":"queue","source":{"type":"git","repository":"org/queue"},"adapter":"adapter","capabilities":["probe"],"actions":[{"id":"custom.drain","title":"排空后重启","effect":"change","supportsBatch":true}],"systemActions":{"custom.drain":"restart-native"}}`), Adapter: []byte("ordinary adapter"), Version: "v1"}
	raw, _ := json.Marshal(r)
	b := p.Bundle{Release: r, Signature: ed25519.Sign(priv, raw)}
	tool, err := b.Verify(pub)
	if err != nil {
		t.Fatal(err)
	}
	task := p.Task{ID: strings.Repeat("1", 64), Node: "node-a", Tool: "queue", Action: "custom.drain", Bundle: tool.Digest, Version: "v1", RepositorySigned: true, RequiresExecutor: true}
	key := strings.Repeat("2", 64)
	var requests, badSignature, forbidden atomic.Int32
	center := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("X-PTO-Node") != task.Node {
			http.Error(w, "denied", 403)
			return
		}
		switch r.URL.Path {
		case "/executor-tasks/" + task.ID:
			n := requests.Add(1)
			if forbidden.Load() == n {
				http.Error(w, "revoked", 403)
				return
			}
			publisher := p.ToolPublisher{Tool: "queue", Repository: "org/queue", PublicKey: pub}
			if badSignature.Load() > 0 {
				publisher.PublicKey = other
			}
			json.NewEncoder(w).Encode(p.ExecutorTask{Task: task, Publisher: &publisher})
		case "/bundles/" + task.Bundle:
			json.NewEncoder(w).Encode(b)
		default:
			http.NotFound(w, r)
		}
	}))
	defer center.Close()
	pool := x509.NewCertPool()
	pool.AddCert(center.Certificate())
	root := t.TempDir()
	var calls atomic.Int32
	var disconnect context.CancelFunc
	host := Host{Directory: filepath.Join(root, "services"), NativeUnits: map[string]string{"queue": "queue-worker.service"}, Systemctl: func(ctx context.Context, args ...string) error {
		if !slices.Equal(args, []string{"restart", "queue-worker.service"}) {
			t.Errorf("unexpected operation: %v", args)
		}
		calls.Add(1)
		// The Agent connection is lost just after the privileged operation starts.
		disconnect()
		return ctx.Err()
	}}
	newServer := func() *Server {
		s, err := New(task.Node, center.URL, &tls.Config{RootCAs: pool}, pub, filepath.Join(root, "journal"), host)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := newServer()
	call := func(s *Server, hash, credential string) p.Result {
		req := httptest.NewRequest("POST", "/tasks/"+task.ID, nil)
		requestContext, cancel := context.WithCancel(req.Context())
		defer cancel()
		disconnect = cancel
		req = req.WithContext(requestContext)
		req.Header.Set("Authorization", "Bearer "+credential)
		req.Header.Set("X-PTO-Task-Digest", hash)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		var res p.Result
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &res) != nil {
			t.Fatalf("executor response %d", rec.Code)
		}
		return res
	}
	if res := call(s, strings.Repeat("a", 64), key); res.Status != "failed" {
		t.Fatal(res)
	}
	if res := call(s, task.Fingerprint(), strings.Repeat("9", 64)); res.Status != "failed" {
		t.Fatal(res)
	}
	badSignature.Store(1)
	if res := call(s, task.Fingerprint(), key); res.Status != "failed" {
		t.Fatal(res)
	}
	badSignature.Store(0)
	forbidden.Store(requests.Load() + 2)
	if res := call(s, task.Fingerprint(), key); res.Status != "failed" {
		t.Fatal(res)
	}
	if calls.Load() != 0 {
		t.Fatal("unauthorized operation ran")
	}
	for _, srv := range []*Server{s, newServer()} {
		if res := call(srv, task.Fingerprint(), key); res.Status != "succeeded" {
			t.Fatal(res)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("operation replayed")
	}
	// A crash after intent was recorded must not run an uncertain action again.
	if err = os.WriteFile(filepath.Join(root, "journal", task.ID+".json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if res := call(newServer(), task.Fingerprint(), key); res.Status != "unknown" || calls.Load() != 1 {
		t.Fatal(res)
	}
}

func TestSignedMaintenanceRequiresApprovedBytesAtExecution(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	program := []byte("#!/bin/sh\nexit 0\n")
	release := p.Release{Manifest: json.RawMessage(`{"apiVersion":"pto-center/v1","id":"example","source":{"type":"git","repository":"org/example"},"adapter":"adapter","maintenanceProgram":"maintenance","capabilities":["probe","install"],"systemActions":{"install":"signed-maintenance"}}`),
		Adapter: []byte("read-only probe"), Version: "v1.0.0", MaintenanceProgram: program}
	raw, _ := json.Marshal(release)
	bundle := p.Bundle{Release: release, Signature: ed25519.Sign(priv, raw)}
	tool, err := bundle.Verify(pub)
	if err != nil {
		t.Fatal(err)
	}
	task := p.Task{ID: strings.Repeat("1", 64), Node: "node-a", Tool: "example", Action: "install", Bundle: tool.Digest, Version: tool.Version, RequiresExecutor: true}
	for _, tc := range []struct {
		name, first, second string
		wantCalls           int32
	}{
		{"missing", "", "", 1},
		{"whole-release", tool.Digest, tool.Digest, 1},
		{"changed-after-download", p.Hash(program), p.Hash([]byte("different program")), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			center := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/executor-tasks/" + task.ID:
					digest := tc.first
					if calls.Add(1) > 1 {
						digest = tc.second
					}
					json.NewEncoder(w).Encode(p.ExecutorTask{Task: task, ApprovedMaintenanceDigest: digest})
				case "/bundles/" + tool.Digest:
					json.NewEncoder(w).Encode(bundle)
				default:
					http.NotFound(w, r)
				}
			}))
			defer center.Close()
			roots := x509.NewCertPool()
			roots.AddCert(center.Certificate())
			root := t.TempDir()
			journal := filepath.Join(root, "journal")
			host := Host{Directory: filepath.Join(root, "services"), Systemctl: func(context.Context, ...string) error {
				t.Fatal("unapproved system operation")
				return nil
			}}
			s, err := New(task.Node, center.URL, &tls.Config{RootCAs: roots}, pub, journal, host)
			if err != nil {
				t.Fatal(err)
			}
			res := s.apply(context.Background(), task.ID, task.Fingerprint(), strings.Repeat("2", 64))
			if res.Status != "failed" || calls.Load() != tc.wantCalls {
				t.Fatalf("result %+v, authorization calls %d", res, calls.Load())
			}
			if _, err := os.Stat(filepath.Join(journal, task.ID+".json")); !os.IsNotExist(err) {
				t.Fatal("unapproved operation reached execution", err)
			}
		})
	}
}
