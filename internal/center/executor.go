package center

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

type grantChange struct {
	Bundle            string   `json:"bundle"`
	Action            string   `json:"action"`
	MaintenanceDigest string   `json:"maintenanceDigest,omitempty"`
	Expected          []string `json:"expectedGroups"`
	Groups            []string `json:"groups"`
}

func (s *Store) publisherFingerprint(tool p.Tool) string {
	if tool.Publisher != nil {
		return p.Hash(tool.Publisher.PublicKey)
	}
	return p.Hash(s.key)
}

// The same reviewed code is reusable across software versions and actions of
// this tool. Action contracts and node group membership are checked separately.
func (s *Store) maintenanceScope(tool p.Tool) string {
	if tool.Manifest.MaintenanceProgram == "" || !p.Digest.MatchString(tool.MaintenanceDigest) {
		return ""
	}
	raw, _ := json.Marshal([]string{"maintenance-program/v1", tool.Manifest.ID,
		strings.ToLower(tool.Manifest.Source.Repository), s.publisherFingerprint(tool), tool.MaintenanceDigest})
	return p.Hash(raw)
}

// Keep the approval across versions only for the same publisher, input
// contract and host operation. Group membership is checked at execution time.
func (s *Store) grantScope(tool p.Tool, id string) string {
	a, ok := tool.Manifest.Action(id)
	op := tool.Manifest.SystemActions[id]
	if !ok || a.Effect != "change" || op == "" {
		return ""
	}
	var config p.Values
	var configVersion int
	if id == "apply-config" {
		config = tool.Schema
		configVersion = tool.Manifest.ConfigSchemaVersion
	}
	input := a.Input
	if input == nil {
		input = p.ClosedInput()
	}
	raw, _ := json.Marshal([]any{tool.Manifest.ID, strings.ToLower(tool.Manifest.Source.Repository),
		s.publisherFingerprint(tool), id, op, input, config, configVersion})
	return p.Hash(raw)
}

type executorDenied string

func (e executorDenied) Error() string { return string(e) }

type executorScopes struct {
	action, operation, program string
}

func (s *Store) executorScopes(tool p.Tool, action string) executorScopes {
	scopes := executorScopes{action: s.grantScope(tool, action), operation: tool.Manifest.SystemActions[action]}
	if scopes.operation == p.SignedMaintenance {
		scopes.program = s.maintenanceScope(tool)
	}
	return scopes
}

func (s *Store) checkExecutorGrant(tx *sql.Tx, tool p.Tool, t p.Task) error {
	return s.executorScopes(tool, t.Action).check(tx, t)
}

func (scopes executorScopes) check(tx *sql.Tx, t p.Task) error {
	if scopes.operation == "" {
		return nil
	}
	if scopes.action == "" {
		return executorDenied("该系统操作缺少有效的动作授权范围")
	}
	agent, err := agentObservation(tx, t.Node)
	if err != nil {
		return err
	}
	if agent == nil || !agent.Executor {
		return executorDenied(t.Node + " 尚未上报节点 root 执行器，请升级 Agent 并核对 pto-executor.socket")
	}
	if scopes.operation == p.SignedMaintenance && !agent.SignedMaintenance {
		return executorDenied(t.Node + " 需要升级 Agent 和执行器以支持签名维护程序")
	}
	if t.Adoption != nil && !agent.AdoptionReady {
		return executorDenied(t.Node + " 需要升级 Agent 和执行器以支持接管与等待空闲")
	}
	var actionAllowed, programAllowed bool
	err = tx.QueryRow(`SELECT count(*)>0, count(review.scope)>0 FROM executor_grants g JOIN nodes n ON n.name=?
		LEFT JOIN executor_grants review ON review.scope=? AND review.group_name=g.group_name
		WHERE g.scope=? AND (g.group_name=n.group_name OR EXISTS(
		SELECT 1 FROM node_extra_groups e WHERE e.node=n.name AND e.label=g.group_name))`,
		t.Node, scopes.program, scopes.action).Scan(&actionAllowed, &programAllowed)
	if err != nil {
		return err
	}
	if !actionAllowed {
		return executorDenied(fmt.Sprintf("%s 所属分组尚未获准执行 %s 的 root 动作 %s", t.Node, t.Tool, t.Action))
	}
	if scopes.operation == p.SignedMaintenance && (scopes.program == "" || !programAllowed) {
		return executorDenied(fmt.Sprintf("%s 的动作授权分组尚未批准 %s 的这份维护代码，请在「管理授权」中核对", t.Node, t.Tool))
	}
	return nil
}

var errGrantsChanged = errors.New("分组授权已被修改，请刷新后重新打开「管理授权」")

func (s *Store) executorGroups(in grantChange, write, program bool) ([]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	tool, err := registeredTool(tx, in.Bundle)
	if err != nil {
		return nil, err
	}
	groups, err := s.syncExecutorGroups(tx, tool, in, write, program)
	if err != nil {
		return nil, err
	}
	return groups, tx.Commit()
}

func (s *Store) syncExecutorGroups(tx *sql.Tx, tool p.Tool, in grantChange, write, program bool) ([]string, error) {
	var scope string
	if program {
		if write && (in.MaintenanceDigest == "" || in.MaintenanceDigest != tool.MaintenanceDigest) {
			return nil, errors.New("请核对并提交所选维护程序的完整 SHA-256")
		}
		scope = s.maintenanceScope(tool)
	} else {
		scope = s.grantScope(tool, in.Action)
	}
	if scope == "" {
		if program {
			return nil, errors.New("该版本没有可审核的签名维护程序")
		}
		return nil, errors.New("该动作未声明系统操作")
	}
	rows, err := tx.Query("SELECT group_name FROM executor_grants WHERE scope=? ORDER BY group_name", scope)
	if err != nil {
		return nil, err
	}
	groups := []string{}
	for rows.Next() {
		var g string
		if err = rows.Scan(&g); err != nil {
			rows.Close()
			return nil, err
		}
		groups = append(groups, g)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || !write {
		return groups, err
	}
	if in.Expected == nil || in.Groups == nil || len(in.Groups) > 500 {
		return nil, errors.New("请提供原分组与新分组")
	}
	slices.Sort(in.Expected)
	if !slices.Equal(in.Expected, groups) {
		return nil, errGrantsChanged
	}
	slices.Sort(in.Groups)
	next := slices.Compact(in.Groups)
	if slices.Equal(groups, next) {
		return groups, nil
	}
	groups = next
	if _, err = tx.Exec("DELETE FROM executor_grants WHERE scope=?", scope); err != nil {
		return nil, err
	}
	for _, g := range groups {
		if len(g) > 80 {
			return nil, errors.New("分组名称超过 80 字节")
		}
		if _, err = tx.Exec("INSERT INTO executor_grants(scope,group_name) VALUES(?,?)", scope, g); err != nil {
			return nil, err
		}
	}
	return groups, nil
}

type toolGrants struct {
	Program []string            `json:"program"`
	Actions map[string][]string `json:"actions"`
}

type toolGrantChange struct {
	Bundle            string     `json:"bundle"`
	MaintenanceDigest string     `json:"maintenanceDigest"`
	Expected          toolGrants `json:"expected"`
	Groups            toolGrants `json:"groups"`
}

// Resolve all visible releases from a single snapshot. Never expose the raw
// scope IDs or return grant information to viewers.
func (s *Store) grantsForTools(tools []p.Tool) (map[string]toolGrants, error) {
	rows, err := s.db.Query("SELECT scope,group_name FROM executor_grants ORDER BY scope,group_name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byScope := make(map[string][]string)
	for rows.Next() {
		var scope, group string
		if err := rows.Scan(&scope, &group); err != nil {
			return nil, err
		}
		byScope[scope] = append(byScope[scope], group)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	groups := func(scope string) []string {
		if scope != "" && byScope[scope] != nil {
			return byScope[scope]
		}
		return []string{}
	}
	result := make(map[string]toolGrants)
	for _, tool := range tools {
		if len(tool.Manifest.SystemActions) == 0 {
			continue
		}
		g := toolGrants{Program: groups(s.maintenanceScope(tool)), Actions: make(map[string][]string)}
		for id := range tool.Manifest.SystemActions {
			g.Actions[id] = groups(s.grantScope(tool, id))
		}
		result[tool.Digest] = g
	}
	return result, nil
}

// Compare the entire editor snapshot and apply all changes atomically. A
// concurrently revoked permission must never be restored by a stale dialog.
func (s *Store) setToolGrants(in toolGrantChange) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	tool, err := registeredTool(tx, in.Bundle)
	if err != nil {
		return err
	}
	actions := tool.Manifest.SystemActions
	if len(actions) == 0 || len(in.Expected.Actions) != len(actions) || len(in.Groups.Actions) != len(actions) ||
		in.Expected.Program == nil || in.Groups.Program == nil {
		return errors.New("请提交所选版本的完整授权设置")
	}
	if tool.MaintenanceDigest != "" {
		_, err = s.syncExecutorGroups(tx, tool, grantChange{MaintenanceDigest: in.MaintenanceDigest,
			Expected: in.Expected.Program, Groups: in.Groups.Program}, true, true)
		if err != nil {
			return err
		}
	} else if in.MaintenanceDigest != "" || len(in.Expected.Program)+len(in.Groups.Program) != 0 {
		return errors.New("该版本没有可审核的签名维护程序")
	}
	for id := range actions {
		_, err = s.syncExecutorGroups(tx, tool, grantChange{Action: id,
			Expected: in.Expected.Actions[id], Groups: in.Groups.Actions[id]}, true, false)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Server) saveToolGrants(w http.ResponseWriter, r *http.Request, admin bool) {
	if !admin {
		http.Error(w, "administrator required", http.StatusForbidden)
		return
	}
	var in toolGrantChange
	if err := decode(w, r, &in, 1<<20); err != nil {
		problem(w, http.StatusBadRequest, err)
		return
	}
	if err := s.Store.setToolGrants(in); err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, errGrantsChanged) {
			code = http.StatusConflict
		}
		problem(w, code, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) executorGrants(w http.ResponseWriter, r *http.Request, admin bool) {
	if !admin {
		http.Error(w, "administrator required", 403)
		return
	}
	in := grantChange{Bundle: r.URL.Query().Get("bundle"), Action: r.URL.Query().Get("action")}
	write := r.Method == http.MethodPost
	if write {
		if err := decode(w, r, &in, 1<<17); err != nil {
			problem(w, 400, err)
			return
		}
	}
	groups, err := s.Store.executorGroups(in, write, r.URL.Path == "/api/maintenance-grants")
	if err != nil {
		code := 400
		if errors.Is(err, errGrantsChanged) {
			code = 409
		}
		problem(w, code, err)
		return
	}
	respond(w, 200, groups)
}

// Return the exact signed bytes that the executor would stage on the node.
func (s *Server) maintenanceProgram(w http.ResponseWriter, r *http.Request, admin bool) {
	if !admin {
		http.Error(w, "administrator required", http.StatusForbidden)
		return
	}
	digest := r.URL.Query().Get("bundle")
	if !p.Digest.MatchString(digest) {
		problem(w, http.StatusBadRequest, errors.New("invalid release digest"))
		return
	}
	var raw, meta []byte
	err := s.Store.db.QueryRowContext(r.Context(), "SELECT raw,meta FROM bundles WHERE digest=?", digest).Scan(&raw, &meta)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	var bundle p.Bundle
	var registered p.Tool
	if err != nil || json.Unmarshal(meta, &registered) != nil || json.Unmarshal(raw, &bundle) != nil {
		http.Error(w, "读取发布包失败", http.StatusInternalServerError)
		return
	}
	if registered.MaintenanceDigest == "" {
		http.NotFound(w, r)
		return
	}
	var verified p.Tool
	if registered.Publisher != nil {
		verified, err = registered.Publisher.Verify(bundle)
	} else {
		verified, err = bundle.Verify(s.Store.key)
	}
	if err != nil || verified.Digest != digest || verified.MaintenanceDigest != registered.MaintenanceDigest {
		http.Error(w, "维护程序与已登记的签名包不符", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+verified.Manifest.ID+`-maintenance"`)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(bundle.Release.MaintenanceProgram)
}

func (s *Store) executorTask(node, key, id string) (p.ExecutorTask, error) {
	var out p.ExecutorTask
	tx, err := s.db.Begin()
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	var raw, meta []byte
	err = tx.QueryRow(`SELECT t.raw,b.meta FROM tasks t JOIN bundles b ON b.digest=t.digest
		JOIN nodes n ON n.name=t.node WHERE t.id=? AND t.node=? AND n.credential=?
		AND t.state='dispatched' AND t.actor='admin'`, id, node, p.Hash([]byte(key))).Scan(&raw, &meta)
	if err != nil {
		return out, err
	}
	var tool p.Tool
	if err = json.Unmarshal(raw, &out.Task); err != nil {
		return out, err
	}
	if err = json.Unmarshal(meta, &tool); err != nil {
		return out, err
	}
	if tool.Manifest.ID == p.ExecutorTool && tool.Publisher == nil && out.Task.Tool == p.ExecutorTool &&
		out.Task.Bundle == tool.Digest && out.Task.Version == tool.Version && out.Task.RequiresExecutor &&
		(out.Task.Action == "update" || out.Task.Action == "rollback") {
		return out, nil
	}
	if tool.Manifest.SystemActions[out.Task.Action] == "" {
		return out, executorDenied("该任务没有系统操作")
	}
	if err = s.checkExecutorGrant(tx, tool, out.Task); err != nil {
		return out, err
	}
	if tool.Manifest.SystemActions[out.Task.Action] == p.SignedMaintenance {
		out.ApprovedMaintenanceDigest = tool.MaintenanceDigest
	}
	out.Publisher = tool.Publisher
	return out, nil
}
