// Package executor handles the privileged part of a dispatched systemd service task.
package executor

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pypto-tools/pto-center/internal/buildversion"
	f "github.com/pypto-tools/pto-center/internal/localfiles"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

type Server struct {
	node, center, journal string
	client                *http.Client
	key                   ed25519.PublicKey
	host                  Host
	operation             chan struct{}
}

func New(node, center string, tlsConfig *tls.Config, key ed25519.PublicKey, journal string, host Host) (*Server, error) {
	u, err := url.Parse(center)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || !p.Name.MatchString(node) {
		return nil, errors.New("expected node name and HTTPS node endpoint")
	}
	if tlsConfig == nil || tlsConfig.RootCAs == nil || tlsConfig.InsecureSkipVerify || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("trusted Center CA and release key required")
	}
	if err = trustedDirectory(journal, 0700); err != nil {
		return nil, err
	}
	if err = trustedDirectory(host.Directory, 0755); err != nil {
		return nil, err
	}
	if host.Systemctl == nil {
		return nil, errors.New("system service manager required")
	}
	for tool, unit := range host.NativeUnits {
		if !p.Name.MatchString(tool) || !validUnit.MatchString(unit) {
			return nil, errors.New("invalid native service mapping")
		}
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Server{node: node, center: strings.TrimRight(center, "/"), journal: journal, client: client, key: key, host: host, operation: make(chan struct{}, 1)}, nil
}

func (s *Server) get(ctx context.Context, path, key string, limit int) ([]byte, error) {
	timeout := 15 * time.Second
	if limit == p.MaxAgentBundle {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", s.center+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("X-PTO-Node", s.node)
	res, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("Center 未授权该任务或制品（HTTP %d）", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	if len(raw) > limit {
		return nil, errors.New("Center 返回的数据过大")
	}
	return raw, err
}

func (s *Server) authorizedTask(ctx context.Context, id, hash, key string) (p.ExecutorTask, error) {
	var a p.ExecutorTask
	raw, err := s.get(ctx, "/executor-tasks/"+id, key, p.MaxTaskBytes+4096)
	if err != nil {
		return a, err
	}
	if err = json.Unmarshal(raw, &a); err != nil {
		return a, err
	}
	t := a.Task
	if err := t.UpdateProxy.Validate(); err != nil {
		return a, err
	}
	if t.ID != id || t.Node != s.node || !t.RequiresExecutor || !p.Digest.MatchString(t.Bundle) || t.Fingerprint() != hash ||
		t.RepositorySigned != (a.Publisher != nil) {
		return a, errors.New("系统任务与 Center 授权不一致")
	}
	return a, nil
}

func (s *Server) authorize(ctx context.Context, id, hash, key string) (p.ExecutorTask, error) {
	a, err := s.authorizedTask(ctx, id, hash, key)
	if err == nil && p.PlatformTool(a.Task.Tool) {
		err = errors.New("平台组件需要独立升级单元")
	}
	return a, err
}

type receipt struct {
	Hash   string   `json:"hash"`
	Result p.Result `json:"result"`
}

func failure(status string, err error) p.Result {
	return p.Result{Status: status, Summary: p.NewPhase(status, "", err.Error()).Summary}
}

func (s *Server) apply(ctx context.Context, id, hash, key string) p.Result {
	deadline := time.Now().Add(p.ExecutorRunLimit)
	select {
	case s.operation <- struct{}{}:
		defer func() { <-s.operation }()
	case <-ctx.Done():
		return failure("failed", ctx.Err())
	}
	auth, err := s.authorize(ctx, id, hash, key)
	if err != nil {
		return failure("failed", err)
	}
	path := filepath.Join(s.journal, id+".json")
	raw, err := f.ReadLimit(path, 8192)
	writeIntent := f.Create
	if err == nil {
		var prior receipt
		if json.Unmarshal(raw, &prior) != nil || prior.Hash != hash ||
			(!p.Final(prior.Result.Status) && prior.Result.Status != p.WaitingIdle) {
			return failure("unknown", errors.New("系统操作曾开始，结果需要核对"))
		}
		if prior.Result.Status != p.WaitingIdle {
			return prior.Result
		}
		// Only an explicit pre-write wait can be retried with this task ID.
		writeIntent = f.Replace
	} else if !errors.Is(err, os.ErrNotExist) {
		return failure("unknown", err)
	}
	t := auth.Task
	raw, err = s.get(ctx, "/bundles/"+t.Bundle, key, p.MaxBundle)
	if err != nil {
		return failure("failed", err)
	}
	var bundle p.Bundle
	if err = json.Unmarshal(raw, &bundle); err != nil {
		return failure("failed", err)
	}
	var tool p.Tool
	if auth.Publisher != nil {
		tool, err = auth.Publisher.Verify(bundle)
	} else {
		tool, err = bundle.Verify(s.key)
	}
	if err != nil {
		return failure("failed", err)
	}
	op := tool.Manifest.SystemActions[t.Action]
	if op == "" || tool.Digest != t.Bundle || tool.Manifest.ID != t.Tool || tool.TargetVersion() != t.Version {
		return failure("failed", errors.New("签名包与系统操作不匹配"))
	}
	if op == p.SignedMaintenance && auth.ApprovedMaintenanceDigest != tool.MaintenanceDigest {
		return failure("failed", errors.New("维护程序 SHA-256 与 Center 管理员批准的代码不符"))
	}
	action, _ := tool.Manifest.Action(t.Action)
	form := action.Input
	if form == nil {
		form = p.ClosedInput()
	}
	params := t.Params
	if params == nil {
		params = p.Values{}
	}
	if err = p.Validate(form, params); err != nil {
		return failure("failed", errors.New("系统任务参数不符合签名清单"))
	}
	if t.Action == "apply-config" {
		if t.SchemaVersion != tool.Manifest.ConfigSchemaVersion || len(t.Values) == 0 {
			return failure("conflict", errors.New("配置 Schema 版本不符或缺少字段"))
		}
		if err = p.ValidateConfigPatch(tool.Schema, t.Values); err != nil {
			return failure("failed", err)
		}
	}
	// Re-check membership and dispatch after downloading/verifying the payload.
	fresh, err := s.authorize(ctx, id, hash, key)
	if err != nil {
		return failure("failed", err)
	}
	if op == p.SignedMaintenance && fresh.ApprovedMaintenanceDigest != tool.MaintenanceDigest {
		return failure("failed", errors.New("维护程序授权已变化，请在 Center 核对"))
	}
	if err = ctx.Err(); err != nil {
		return failure("failed", err)
	}
	start, _ := json.Marshal(receipt{Hash: hash})
	if err = writeIntent(path, start, 0600); err != nil {
		return failure("unknown", err)
	}
	// Once the intent is durable the executor owns the operation until its receipt is recorded.
	operation, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	var result p.Result
	switch op {
	case p.SignedMaintenance:
		result = signedMaintenance(operation, s.journal, t, bundle.Release)
		if result.Status == p.WaitingIdle && !action.CanWaitForIdle() {
			result = failure("unknown", errors.New("该操作不能等待空闲，请核对执行结果"))
		}
	case "native-maintenance":
		result = s.host.maintenance(operation, s.journal, t, bundle.Release)
	default:
		result = s.host.apply(operation, t, op, bundle.Release)
	}
	out, _ := json.Marshal(receipt{Hash: hash, Result: result})
	if err = f.Replace(path, out, 0600); err != nil {
		return failure("unknown", errors.New("系统操作回执未持久化，请核对本机"))
	}
	if op == "deploy" {
		if err := pruneReleases(filepath.Join(s.host.Directory, t.Tool), s.journal); err != nil {
			log.Printf("release cleanup for %s: %v", t.Tool, err)
		}
	}
	return result
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/ready" {
		w.Header().Set(p.IdleWaitHeader, "1")
		w.Header().Set(p.UpdateProxyHeader, "1")
		w.Header().Set(p.SignedMaintenanceHeader, "1")
		w.Header().Set(p.ExecutorVersionHeader, buildversion.Current())
		w.WriteHeader(http.StatusNoContent)
		return
	}
	serveTask(w, r, s.apply)
}

func serveTask(w http.ResponseWriter, r *http.Request, apply func(context.Context, string, string, string) p.Result) {
	id, ok := strings.CutPrefix(r.URL.Path, "/tasks/")
	key, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	hash := r.Header.Get("X-PTO-Task-Digest")
	if r.Method != "POST" || !ok || !bearer || !p.Digest.MatchString(id) || !p.Digest.MatchString(key) || !p.Digest.MatchString(hash) {
		http.Error(w, "invalid executor request", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), p.ExecutorRunLimit)
	defer cancel()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(apply(ctx, id, hash, key))
}
