package center

import (
	"bytes"
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pypto-tools/pto-center/internal/buildversion"
	"github.com/pypto-tools/pto-center/internal/hoststatus"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

//go:embed index.html
var page []byte

//go:embed app.js
var js []byte

//go:embed notices.js
var noticesJS []byte

//go:embed login.js
var loginJS []byte

//go:embed topology.js
var topologyJS []byte

//go:embed fleet-views.js
var fleetViewsJS []byte

//go:embed workflows.js
var workflowsJS []byte

//go:embed publishers.js
var publishersJS []byte

//go:embed tool-release.yml
var toolReleaseWorkflow []byte

//go:embed style.css
var css []byte

//go:embed favicon.ico
var favicon []byte

type Server struct {
	Store           *Store
	Supervised      bool
	Admin, Viewer   string
	GitHubToken     string
	GitHubTransport http.RoundTripper
	syncMu          sync.Mutex
	mu              sync.Mutex
	peers           map[string]*nodePeer
	hostStatus      *p.HostStatus
	hostStatusAt    int64
}

func New(s *Store, admin, viewer string) *Server {
	return &Server{Store: s, Admin: admin, Viewer: viewer, peers: map[string]*nodePeer{}}
}
func (s *Server) MonitorHost(ctx context.Context) {
	tick := time.NewTicker(hoststatus.Interval)
	defer tick.Stop()
	for ctx.Err() == nil {
		sample := hoststatus.Collect(ctx)
		s.mu.Lock()
		s.hostStatus, s.hostStatusAt = &sample, time.Now().Unix()
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
func (s *Server) wake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, peer := range s.peers {
		select {
		case peer.wake <- struct{}{}:
		default:
		}
	}
}
func respond(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}
func problem(w http.ResponseWriter, code int, err error) {
	respond(w, code, map[string]string{"error": err.Error()})
}
func workflowProblem(w http.ResponseWriter, err error) {
	var invalid workflowInputError
	switch {
	case errors.Is(err, sql.ErrNoRows):
		problem(w, http.StatusNotFound, errors.New("未找到工作流或运行记录"))
	case errors.Is(err, errWorkflowConflict), errors.Is(err, errNodeReplaced):
		problem(w, http.StatusConflict, err)
	case errors.As(err, &invalid), errors.Is(err, errInvalidRegistrations):
		problem(w, http.StatusBadRequest, err)
	default:
		problem(w, http.StatusInternalServerError, errors.New("读写工作流失败"))
	}
}
func decode(w http.ResponseWriter, r *http.Request, out any, limit int64) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	var tail any
	if err := d.Decode(&tail); err != io.EOF {
		return errors.New("expected one JSON document")
	}
	return nil
}
func (s *Server) AdminHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if r.Method == "GET" {
			switch r.URL.Path {
			case "/", "/login":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Write(page)
				return
			case "/style.css":
				w.Header().Set("Content-Type", "text/css")
				w.Write(css)
				return
			case "/favicon.ico":
				w.Header().Set("Content-Type", "image/x-icon")
				w.Header().Set("Cache-Control", "public, max-age=86400")
				w.Write(favicon)
				return
			case "/notices.js":
				w.Header().Set("Content-Type", "application/javascript")
				w.Write(noticesJS)
				return
			case "/login.js":
				w.Header().Set("Content-Type", "application/javascript")
				w.Write(loginJS)
				return
			case "/app.js":
				w.Header().Set("Content-Type", "application/javascript")
				w.Write(js)
				return
			case "/topology.js":
				w.Header().Set("Content-Type", "application/javascript")
				w.Write(topologyJS)
				return
			case "/fleet-views.js":
				w.Header().Set("Content-Type", "application/javascript")
				w.Write(fleetViewsJS)
				return
			case "/workflows.js":
				w.Header().Set("Content-Type", "application/javascript")
				w.Write(workflowsJS)
				return
			case "/publishers.js":
				w.Header().Set("Content-Type", "application/javascript")
				w.Write(publishersJS)
				return
			}
		}
		if r.Method == http.MethodPost && !validWebPost(r) {
			http.Error(w, "invalid request origin", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/login" {
			s.login(w, r)
			return
		}
		name, key, basic := r.BasicAuth()
		token := webBearer(r)
		if !basic || !s.validPassword(name, key) {
			var err error
			name, err = s.webRole(r.Context(), token)
			if err != nil {
				problem(w, http.StatusInternalServerError, errors.New("无法核对登录会话"))
				return
			}
		}
		admin, viewer := name == "admin", name == "viewer"
		if !admin && !viewer {
			if r.Header.Get("X-PTO-Request") != "1" && token == "" {
				w.Header().Set("WWW-Authenticate", `Basic realm="pto-center", charset="UTF-8"`)
			}
			problem(w, http.StatusUnauthorized, errors.New("请登录 PTO Center"))
			return
		}
		if r.Method == "GET" {
			switch r.URL.Path {
			case "/tool-release.yml":
				w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
				w.Header().Set("Content-Disposition", `attachment; filename="publish-tool.yml"`)
				workflow := string(toolReleaseWorkflow)
				if v := buildversion.Release; strings.HasPrefix(v, "v") && p.Version.MatchString(v) {
					workflow = strings.Replace(workflow, "PTO_PACK_VERSION: latest", "PTO_PACK_VERSION: "+v, 1)
				}
				io.WriteString(w, workflow)
			case "/api/version":
				if err := s.Store.db.PingContext(r.Context()); err != nil {
					problem(w, http.StatusServiceUnavailable, err)
					return
				}
				respond(w, http.StatusOK, map[string]string{
					"version": buildversion.Current(), "platform": runtime.GOOS + "/" + runtime.GOARCH,
					"apiVersion": "pto-center/v1",
				})
			case "/api/workflows":
				var before int64
				if cursor := r.URL.Query().Get("before"); cursor != "" {
					var err error
					before, err = strconv.ParseInt(cursor, 10, 64)
					if err != nil || before < 1 {
						problem(w, 400, errors.New("invalid workflow cursor"))
						return
					}
				}
				catalog, err := s.Store.Workflows(before)
				if err != nil {
					workflowProblem(w, err)
					return
				}
				respond(w, 200, catalog)
			case "/api/workflow-run":
				id := r.URL.Query().Get("id")
				if !p.Digest.MatchString(id) {
					problem(w, 400, errors.New("invalid workflow run ID"))
					return
				}
				run, err := s.Store.WorkflowRun(id, r.URL.Query().Get("node"))
				if err != nil {
					workflowProblem(w, err)
					return
				}
				respond(w, 200, run)
			case "/api/state":
				state, err := s.Store.State()
				if err != nil {
					problem(w, 500, err)
					return
				}
				s.mu.Lock()
				state.CenterStatus, state.CenterStatusAt = s.hostStatus, s.hostStatusAt
				for i := range state.Nodes {
					node := &state.Nodes[i]
					peer := s.peers[node.Name]
					node.Online = peer != nil && peer.registration == node.Registration
					node.CanProxy = node.Online && peer.proxy
				}
				s.mu.Unlock()
				updates, err := s.centerUpdateInfo()
				if err != nil {
					problem(w, 500, err)
					return
				}
				var grants map[string]toolGrants
				if admin {
					grants, err = s.Store.grantsForTools(state.Tools)
					if err != nil {
						problem(w, 500, err)
						return
					}
				}
				respond(w, 200, struct {
					State
					Role         string                `json:"role"`
					CenterUpdate centerUpdateInfo      `json:"centerUpdate"`
					ToolGrants   map[string]toolGrants `json:"toolGrants,omitempty"`
				}{state, name, updates, grants})
			case "/api/agent-versions":
				node := r.URL.Query().Get("node")
				if !p.Name.MatchString(node) {
					problem(w, 400, errors.New("invalid node name"))
					return
				}
				history, err := s.Store.agentVersions(node)
				if err != nil {
					problem(w, 500, err)
					return
				}
				respond(w, 200, history)
			case "/api/maintenance-program":
				s.maintenanceProgram(w, r, admin)
			case "/api/executor-grants", "/api/maintenance-grants":
				s.executorGrants(w, r, admin)
			case "/api/rollout":
				id := r.URL.Query().Get("id")
				if !p.Digest.MatchString(id) {
					problem(w, 400, errors.New("invalid rollout ID"))
					return
				}
				round, err := s.Store.Rollout(id)
				if errors.Is(err, sql.ErrNoRows) {
					http.NotFound(w, r)
					return
				}
				if err != nil {
					problem(w, 500, err)
					return
				}
				respond(w, 200, round)
			case "/api/history":
				before, err := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
				if err != nil || before <= 0 {
					problem(w, 400, errors.New("invalid history cursor"))
					return
				}
				tasks, more, err := s.Store.History(before)
				if err != nil {
					problem(w, 500, err)
					return
				}
				respond(w, 200, map[string]any{"tasks": tasks, "moreTasks": more})
			case "/api/sources":
				sources, err := s.sources()
				if err != nil {
					problem(w, 500, err)
					return
				}
				respond(w, 200, sources)
			default:
				http.NotFound(w, r)
			}
			return
		}
		if r.Method != "POST" {
			http.Error(w, "method not allowed", 405)
			return
		}
		switch r.URL.Path {
		case "/api/logout":
			if token == "" {
				problem(w, http.StatusBadRequest, errors.New("退出需要网页会话"))
				return
			}
			if _, err := s.Store.db.ExecContext(r.Context(), "DELETE FROM web_sessions WHERE digest=?", s.sessionDigest(name, token)); err != nil {
				problem(w, http.StatusInternalServerError, errors.New("退出登录失败"))
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/api/executor-grants", "/api/maintenance-grants":
			s.executorGrants(w, r, admin)
		case "/api/tool-grants":
			s.saveToolGrants(w, r, admin)
		case "/api/tool-publisher", "/api/check-tool-release":
			if !admin {
				http.Error(w, "administrator required", 403)
				return
			}
			var info PublisherInfo
			var err error
			if r.URL.Path == "/api/tool-publisher" {
				var in struct {
					p.ToolPublisher
					Expected      string `json:"expectedFingerprint"`
					RepositoryKey bool   `json:"repositoryKey"`
				}
				if err = decode(w, r, &in, 4096); err == nil {
					info, err = s.Store.setPublisher(in.ToolPublisher, in.Expected, in.RepositoryKey)
				}
			} else {
				var in struct {
					Tool string `json:"tool"`
				}
				if err = decode(w, r, &in, 1024); err == nil {
					info, err = s.checkPublisher(r.Context(), in.Tool, true)
				}
			}
			if err != nil {
				code := http.StatusBadRequest
				if errors.Is(err, errPublisherChanged) {
					code = http.StatusConflict
				}
				if errors.Is(err, sql.ErrNoRows) {
					code = http.StatusNotFound
				}
				problem(w, code, err)
				return
			}
			respond(w, 200, info)
		case "/api/platform-sync":
			if !admin {
				http.Error(w, "administrator required", 403)
				return
			}
			tools, err := s.syncPlatformRelease(r.Context())
			if err != nil {
				problem(w, http.StatusBadGateway, err)
				return
			}
			respond(w, 200, tools)
		case "/api/center-update":
			if !admin {
				http.Error(w, "administrator required", 403)
				return
			}
			if !s.Supervised {
				problem(w, 409, errors.New("中心机执行器未启用"))
				return
			}
			var in centerChangeRequest
			if err := decode(w, r, &in, 4096); err != nil {
				problem(w, 400, err)
				return
			}
			change, err := s.Store.queueCenterChange(in, buildversion.Current())
			if err != nil {
				problem(w, 409, err)
				return
			}
			respond(w, http.StatusAccepted, change)
		case "/api/workflows", "/api/workflow-run":
			if !admin {
				http.Error(w, "administrator required", 403)
				return
			}
			if r.URL.Path == "/api/workflows" {
				var in WorkflowDefinition
				if err := decode(w, r, &in, 64<<10); err != nil {
					problem(w, 400, err)
					return
				}
				template, err := s.Store.SaveWorkflow(in)
				if err != nil {
					workflowProblem(w, err)
					return
				}
				respond(w, 200, template)
				return
			}
			var in WorkflowStart
			if err := decode(w, r, &in, 64<<10); err != nil {
				problem(w, 400, err)
				return
			}
			id, err := s.Store.StartWorkflow(name, in)
			if err != nil {
				workflowProblem(w, err)
				return
			}
			s.wake()
			respond(w, 200, map[string]string{"id": id})
		case "/api/rollout-preview":
			if !admin {
				http.Error(w, "administrator required", 403)
				return
			}
			var in RolloutRequest
			if err := decode(w, r, &in, 4096); err != nil {
				problem(w, 400, err)
				return
			}
			plan, err := s.Store.preview(name, false, Selection{}, &in)
			if err != nil {
				problem(w, 400, err)
				return
			}
			respond(w, 200, plan)
		case "/api/preview":
			var in Selection
			if err := decode(w, r, &in, 1<<20); err != nil {
				problem(w, 400, err)
				return
			}
			plan, err := s.Store.Preview(name, viewer, in)
			if err != nil {
				code := http.StatusBadRequest
				if errors.Is(err, errNodeReplaced) {
					code = http.StatusConflict
				}
				problem(w, code, err)
				return
			}
			respond(w, 200, plan)
		case "/api/cancel-wait":
			if !admin {
				http.Error(w, "administrator required", http.StatusForbidden)
				return
			}
			var in struct {
				ID string `json:"taskId"`
			}
			if err := decode(w, r, &in, 1024); err != nil {
				problem(w, 400, err)
				return
			}
			if err := s.Store.cancelWait(in.ID); err != nil {
				problem(w, 409, err)
				return
			}
			s.wake()
			respond(w, 200, map[string]string{"state": "cancelled"})
		case "/api/publish":
			var in struct {
				ID string `json:"id"`
			}
			if err := decode(w, r, &in, 1024); err != nil {
				problem(w, 400, err)
				return
			}
			plan, err := s.Store.Publish(name, in.ID)
			if err != nil {
				problem(w, 409, err)
				return
			}
			s.wake()
			respond(w, 200, plan)
		case "/api/register", "/api/import":
			if !admin {
				http.Error(w, "administrator required", 403)
				return
			}
			var raw []byte
			var err error
			var in struct{ Repository, Commit, Path string }
			if r.URL.Path == "/api/import" {
				if err = decode(w, r, &in, 8192); err == nil {
					raw, err = s.githubBundle(r.Context(), in.Repository, in.Commit, in.Path, p.MaxAgentBundle)
				}
			} else {
				raw, err = io.ReadAll(http.MaxBytesReader(w, r.Body, p.MaxAgentBundle))
			}
			if err != nil {
				problem(w, 400, err)
				return
			}
			tool, err := s.registerSource(raw, in.Repository, in.Commit, in.Path, nil)
			if err != nil {
				problem(w, 400, err)
				return
			}
			s.wake()
			respond(w, 201, tool)
		case "/api/sync":
			if !admin {
				http.Error(w, "administrator required", 403)
				return
			}
			sources, err := s.Sync(r.Context())
			if err != nil {
				problem(w, 502, err)
				return
			}
			respond(w, 200, sources)
		case "/api/invite":
			if !admin {
				http.Error(w, "administrator required", 403)
				return
			}
			var in struct {
				Name, Group string
				Groups      []string
			}
			if err := decode(w, r, &in, 64<<10); err != nil {
				problem(w, 400, err)
				return
			}
			token, err := s.Store.Invite(in.Name, append([]string{in.Group}, in.Groups...)...)
			if err != nil {
				problem(w, 400, err)
				return
			}
			respond(w, 201, map[string]string{"invite": token})
		case "/api/delete-node":
			if !admin {
				http.Error(w, "administrator required", 403)
				return
			}
			s.deleteNode(w, r)
		case "/api/node-update-proxy", "/api/test-node-update-proxy":
			if !admin {
				http.Error(w, "administrator required", 403)
				return
			}
			if r.URL.Path == "/api/test-node-update-proxy" {
				s.testNodeProxy(w, r)
			} else {
				s.editUpdateProxy(w, r)
			}
		case "/api/node-groups":
			if !admin {
				http.Error(w, "administrator required", 403)
				return
			}
			var in struct {
				Name                   string
				Registration           int64
				Groups, ExpectedGroups []string
			}
			if err := decode(w, r, &in, 128<<10); err != nil {
				problem(w, 400, err)
				return
			}
			if err := s.Store.setGroups(in.Name, in.ExpectedGroups, in.Groups, in.Registration); err != nil {
				code := http.StatusBadRequest
				if errors.Is(err, errGroupsChanged) || errors.Is(err, errNodeReplaced) {
					code = http.StatusConflict
				} else if errors.Is(err, sql.ErrNoRows) {
					code = http.StatusNotFound
				}
				problem(w, code, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9_-]+/[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)
var commitName = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (s *Server) githubBundle(ctx context.Context, repo, commit, path string, limit int64) ([]byte, error) {
	switch {
	case !repoName.MatchString(repo):
		return nil, errors.New("请按 owner/repository 格式填写 GitHub 仓库，例如 pypto-tools/pto-center。")
	case !commitName.MatchString(commit):
		return nil, errors.New("请填写完整的 40 位小写十六进制 Git 提交 ID。")
	case !p.SafePath(path):
		return nil, errors.New("请填写发布包在仓库内的相对路径，例如 releases/tool.json。")
	}
	return s.github(ctx, "https://api.github.com/repos/"+repo+"/contents/"+path+"?ref="+commit, "application/vnd.github.raw+json", limit)
}
func (s *Server) github(ctx context.Context, address, accept string, limit int64) ([]byte, error) {
	return s.githubDownload(ctx, address, accept, limit, false)
}
func (s *Server) githubDownload(ctx context.Context, address, accept string, limit int64, releaseAsset bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	if s.GitHubToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.GitHubToken)
	}
	client := http.Client{Transport: s.GitHubTransport, Timeout: 45 * time.Second, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if !releaseAsset {
			return http.ErrUseLastResponse
		}
		if len(via) > 3 || next.URL.Scheme != "https" || next.URL.User != nil ||
			(next.URL.Host != "release-assets.githubusercontent.com" && next.URL.Host != "objects.githubusercontent.com") {
			return errors.New("unexpected GitHub release asset redirect")
		}
		next.Header.Del("Authorization")
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub returned %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("GitHub response exceeds limit")
	}
	return data, err
}
func (s *Server) NodeHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path == "/enroll" && r.Method == "POST" {
			var in struct{ Node, Invite, Credential string }
			if err := decode(w, r, &in, 8192); err != nil {
				problem(w, 400, err)
				return
			}
			if err := s.Store.Enroll(in.Node, in.Invite, in.Credential); err != nil {
				http.Error(w, "invalid enrollment", 403)
				return
			}
			w.WriteHeader(204)
			return
		}
		reporting := r.Method == "POST" && r.URL.Path == "/status"
		if r.Method != "GET" && !reporting {
			http.NotFound(w, r)
			return
		}
		node := r.Header.Get("X-PTO-Node")
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		authenticated, err := s.Store.authenticate(node, token)
		if err != nil {
			log.Printf("authenticate node: %v", err)
			http.Error(w, "无法核对节点身份", http.StatusInternalServerError)
			return
		}
		if !ok || !authenticated {
			http.Error(w, "invalid node credential", 403)
			return
		}
		if reporting {
			var status *p.HostStatus
			if err := decode(w, r, &status, p.MaxHostStatusBytes); err != nil || status == nil {
				http.Error(w, "invalid host status", 400)
				return
			}
			if err := status.Validate(); err != nil {
				problem(w, 400, err)
				return
			}
			if err := s.Store.saveHostStatus(node, token, *status, readComponents(r.Header)); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					http.Error(w, "invalid node credential", 403)
				} else {
					http.Error(w, "could not save host status", 500)
				}
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path == "/connect" {
			s.servePeer(w, r, node)
			return
		}
		if id, ok := strings.CutPrefix(r.URL.Path, "/executor-tasks/"); ok && p.Digest.MatchString(id) {
			task, err := s.Store.executorTask(node, token, id)
			if err != nil {
				var denied executorDenied
				if errors.Is(err, sql.ErrNoRows) || errors.As(err, &denied) {
					http.Error(w, "当前节点没有已派发且已授权的管理员系统任务", http.StatusForbidden)
				} else {
					log.Printf("load executor task %s for %s: %v", id, node, err)
					http.Error(w, "无法读取管理员系统任务", http.StatusInternalServerError)
				}
				return
			}
			respond(w, 200, task)
			return
		}
		if digest, ok := strings.CutPrefix(r.URL.Path, "/tool-publishers/"); ok && p.Digest.MatchString(digest) {
			var meta []byte
			err := s.Store.db.QueryRow("SELECT meta FROM bundles WHERE digest=? AND "+dispatchedBundle, digest, node, digest, p.Hash([]byte(token))).Scan(&meta)
			var tool p.Tool
			if err != nil || json.Unmarshal(meta, &tool) != nil || tool.Publisher == nil {
				http.NotFound(w, r)
				return
			}
			respond(w, 200, tool.Publisher)
			return
		}
		if digest, ok := strings.CutPrefix(r.URL.Path, "/bundles/"); ok && p.Digest.MatchString(digest) {
			var raw []byte
			err := s.Store.db.QueryRow("SELECT raw FROM bundles WHERE digest=? AND "+dispatchedBundle, digest, node, digest, p.Hash([]byte(token))).Scan(&raw)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			http.ServeContent(w, r, "bundle.json", time.Time{}, bytes.NewReader(raw))
			return
		}
		http.NotFound(w, r)
	})
}

const dispatchedBundle = `EXISTS(SELECT 1 FROM tasks t JOIN nodes n ON n.name=t.node
	WHERE t.node=? AND t.digest=? AND n.credential=? AND t.state='dispatched')`

func (s *Server) servePeer(w http.ResponseWriter, r *http.Request, node string) {
	inv, err := reportedAgent(r.Header)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	dispatch := dispatchPeer{credentialHash: p.Hash([]byte(key)), publishers: r.Header.Get(p.ToolPublisherHeader) == "1",
		idleWait: r.Header.Get(p.IdleWaitHeader) == "1",
		proxy:    r.Header.Get(p.UpdateProxyHeader) == "1", executorUpdates: r.Header.Get(p.ExecutorUpdatesHeader) == "1",
		signedBundles: r.Header.Get(p.SignedMaintenanceHeader) == "0" || r.Header.Get(p.SignedMaintenanceHeader) == "1"}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	s.mu.Lock()
	if err := s.Store.db.QueryRowContext(ctx, nodeRegistration, node, dispatch.credentialHash).Scan(&dispatch.registration); err != nil {
		s.mu.Unlock()
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "无法确认节点身份", http.StatusForbidden)
		} else {
			http.Error(w, "读取节点登记失败", http.StatusInternalServerError)
		}
		return
	}
	previous := s.peers[node]
	if previous != nil && previous.registration == dispatch.registration {
		s.mu.Unlock()
		http.Error(w, "node already connected", 409)
		return
	}
	if previous != nil {
		previous.cancel()
	}
	peer := &nodePeer{registration: dispatch.registration, proxy: dispatch.proxy, cancel: cancel,
		wake: make(chan struct{}, 1), done: make(chan struct{})}
	if r.Header.Get(p.ProxyCheckHeader) == "1" {
		peer.checks = make(chan *nodeProxyCall, 1)
	}
	s.peers[node] = peer
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.peers[node] == peer {
			delete(s.peers, node)
		}
		close(peer.done)
	}()
	upgrader := websocket.Upgrader{HandshakeTimeout: 10 * time.Second}
	ws, err := upgrader.Upgrade(w, r, http.Header{p.HostStatusHeader: {"1"}, p.IdleWaitHeader: {"1"}})
	if err != nil {
		return
	}
	defer ws.Close()
	if err := s.Store.recordAgentConnection(node, key, inv); err != nil {
		return
	}
	ws.SetReadLimit(p.MaxReplyBytes)
	seen := func() {
		_, _ = s.Store.db.ExecContext(ctx, "UPDATE nodes SET seen=? WHERE name=? AND credential=?", time.Now().Unix(), node, dispatch.credentialHash)
	}
	seen()
	ws.SetReadDeadline(time.Now().Add(90 * time.Second))
	ws.SetPongHandler(func(string) error { ws.SetReadDeadline(time.Now().Add(90 * time.Second)); seen(); return nil })
	replies := make(chan p.NodeResponse)
	go func() {
		defer cancel()
		for {
			var rep p.NodeResponse
			if ws.ReadJSON(&rep) != nil {
				return
			}
			select {
			case replies <- rep:
			case <-ctx.Done():
				return
			}
		}
	}()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	var active *p.Task
	var checking *nodeProxyCall
	for {
		if !s.Store.Auth(node, key) {
			return
		}
		if active == nil {
			t, err := s.Store.nextForAgent(ctx, node, dispatch)
			if err == nil {
				ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if ws.WriteJSON(t) != nil {
					return
				}
				active = &t
			} else if !errors.Is(err, sql.ErrNoRows) {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-peer.wake:
		case check := <-peer.checks:
			if check.ctx.Err() != nil {
				continue
			}
			ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if ws.WriteJSON(p.NodeCommand{ProxyCheck: &check.request}) != nil {
				return
			}
			checking = check
		case <-ping.C:
			if err := ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
				return
			}
		case frame := <-replies:
			if report := frame.ProxyCheck; report != nil {
				if frame.Reply != nil {
					return
				}
				if checking != nil && report.ID == checking.request.ID {
					checking.result <- *report
					checking = nil
				}
				continue
			}
			reply := frame.Reply
			if reply == nil || active == nil || reply.ID != active.ID {
				return
			}
			if reply.Result.Status == "progress" {
				if err := s.Store.progress(*active, reply.Result); err != nil {
					return
				}
				continue
			}
			if s.Store.finish(*active, *reply) != nil {
				return
			}
			active = nil
			seen()
		}
	}
}

// Listen only on explicit loopback demo addresses or addresses belonging to the configured overlay.
func Listen(address, device string, local bool) (net.Listener, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsUnspecified() {
		return nil, errors.New("an explicit IP is required")
	}
	if local {
		if !ip.IsLoopback() {
			return nil, errors.New("demo listeners require loopback")
		}
		return net.Listen("tcp", address)
	}
	if ip.IsLoopback() {
		return nil, errors.New("use --local for loopback")
	}
	iface, err := net.InterfaceByName(device)
	if err != nil {
		return nil, err
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return nil, err
	}
	for _, addr := range addrs {
		if a, ok := addr.(*net.IPNet); ok && a.IP.Equal(ip) {
			return listenOnDevice(address, device)
		}
	}
	return nil, fmt.Errorf("address %s does not belong to %s", host, device)
}

func ReadSecret(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	x := strings.TrimSpace(string(raw))
	if len(x) < 24 {
		return "", errors.New("credential must have at least 24 characters")
	}
	return x, nil
}
