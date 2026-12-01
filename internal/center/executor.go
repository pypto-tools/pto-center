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
	Bundle   string   `json:"bundle"`
	Action   string   `json:"action"`
	Expected []string `json:"expectedGroups"`
	Groups   []string `json:"groups"`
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
	publisher := p.Hash(s.key)
	if tool.Publisher != nil {
		publisher = p.Hash(tool.Publisher.PublicKey)
	}
	input := a.Input
	if input == nil {
		input = p.ClosedInput()
	}
	raw, _ := json.Marshal([]any{tool.Manifest.ID, strings.ToLower(tool.Manifest.Source.Repository),
		publisher, id, op, input, config, configVersion})
	return p.Hash(raw)
}

type executorDenied string

func (e executorDenied) Error() string { return string(e) }

func (s *Store) checkExecutorGrant(tx *sql.Tx, tool p.Tool, t p.Task) error {
	return checkExecutorScope(tx, s.grantScope(tool, t.Action), t)
}

func checkExecutorScope(tx *sql.Tx, scope string, t p.Task) error {
	if scope == "" {
		return nil
	}
	agent, err := agentObservation(tx, t.Node)
	if err != nil {
		return err
	}
	if agent == nil || !agent.Executor {
		return executorDenied(t.Node + " 尚未上报节点 root 执行器，请升级 Agent 并核对 pto-executor.socket")
	}
	var ok bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM executor_grants g JOIN nodes n ON n.name=?
		WHERE g.scope=? AND (g.group_name=n.group_name OR EXISTS(
		SELECT 1 FROM node_extra_groups e WHERE e.node=n.name AND e.label=g.group_name)))`,
		t.Node, scope).Scan(&ok)
	if err == nil && !ok {
		return executorDenied(fmt.Sprintf("%s 所属分组尚未获准执行 %s 的 root 动作 %s", t.Node, t.Tool, t.Action))
	}
	return err
}

var errGrantsChanged = errors.New("分组授权已被修改，请重新打开放行设置")

func (s *Store) executorGroups(in grantChange, write bool) ([]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	tool, err := registeredTool(tx, in.Bundle)
	if err != nil {
		return nil, err
	}
	scope := s.grantScope(tool, in.Action)
	if scope == "" {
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
	groups = slices.Compact(in.Groups)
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
	return groups, tx.Commit()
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
	groups, err := s.Store.executorGroups(in, write)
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
	out.Publisher = tool.Publisher
	return out, nil
}
