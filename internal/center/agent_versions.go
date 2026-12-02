package center

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

var errTaskTarget = errors.New("目标主机不可用")

type componentReport struct {
	agentVersion, instance, executor, executorVersion string
	managed, signedMaintenance                        bool
}

func readComponents(h http.Header) componentReport {
	return componentReport{agentVersion: h.Get(p.AgentVersionHeader), instance: h.Get(p.WorkerInstanceHeader),
		executor: h.Get(p.ExecutorHeader), executorVersion: h.Get(p.ExecutorVersionHeader), managed: h.Get(p.ExecutorManagedHeader) == "1",
		signedMaintenance: h.Get(p.SignedMaintenanceHeader) == "1"}
}

func (r componentReport) apply(inv *p.Inventory) error {
	if r.executorVersion != "" && (r.executor != "1" || !p.Version.MatchString(r.executorVersion)) || (r.managed || r.signedMaintenance) && r.executorVersion == "" {
		return errors.New("invalid executor identity")
	}
	inv.Executor, inv.ExecutorVersion, inv.ExecutorManaged = r.executor == "1", r.executorVersion, r.managed
	inv.SignedMaintenance = r.signedMaintenance
	return nil
}

func reportedAgent(h http.Header) (*p.Inventory, error) {
	report := readComponents(h)
	version, platform, managed := report.agentVersion, h.Get(p.AgentPlatformHeader), h.Get(p.AgentManagedHeader)
	if version == "" && platform == "" && managed == "" {
		return nil, nil
	}
	if !p.Version.MatchString(version) || !p.AgentPlatform.MatchString(platform) || (managed != "" && managed != "1") {
		return nil, errors.New("invalid agent identity")
	}
	inv := p.AgentInventory(version, platform, managed == "1")
	inv.WorkerInstance = report.instance
	if inv.WorkerInstance != "" && !p.Digest.MatchString(inv.WorkerInstance) {
		return nil, errors.New("invalid agent worker instance")
	}
	if err := report.apply(&inv); err != nil {
		return nil, err
	}
	return &inv, nil
}

func agentObservation(tx *sql.Tx, node string) (*p.Inventory, error) {
	return toolObservation(tx, node, p.AgentTool)
}

func toolObservation(tx *sql.Tx, node, tool string) (*p.Inventory, error) {
	var raw []byte
	err := tx.QueryRow("SELECT raw FROM inventory WHERE node=? AND tool=?", node, tool).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var inv p.Inventory
	err = json.Unmarshal(raw, &inv)
	return &inv, err
}

func recordExecutorObservation(tx *sql.Tx, node string, agent *p.Inventory) error {
	if agent == nil || agent.ExecutorVersion == "" {
		_, err := tx.Exec("DELETE FROM inventory WHERE node=? AND tool=?", node, p.ExecutorTool)
		return err
	}
	inv := p.AgentInventory(agent.ExecutorVersion, agent.Platform, agent.ExecutorManaged)
	raw, err := json.Marshal(inv)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT OR REPLACE INTO inventory(node,tool,raw,seen) VALUES(?,?,?,?)", node, p.ExecutorTool, raw, time.Now().Unix())
	return err
}

func (s *Store) recordAgentConnection(node, key string, inv *p.Inventory) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var ok int
	if err = tx.QueryRow("SELECT 1 FROM nodes WHERE name=? AND credential=?", node, p.Hash([]byte(key))).Scan(&ok); err != nil {
		return err
	}
	if inv == nil {
		_, err = tx.Exec("DELETE FROM inventory WHERE node=? AND tool=?", node, p.AgentTool)
	} else {
		old, err := agentObservation(tx, node)
		if err != nil {
			return err
		}
		now := time.Now().Unix()
		if old == nil || inv.Running != old.Running || inv.Platform != old.Platform {
			if _, err := tx.Exec("INSERT INTO agent_versions(node,version,platform,seen) VALUES(?,?,?,?)", node, inv.Running, inv.Platform, now); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(inv)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT OR REPLACE INTO inventory(node,tool,raw,seen) VALUES(?,?,?,?)", node, p.AgentTool, raw, now); err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	if err = recordExecutorObservation(tx, node, inv); err != nil {
		return err
	}
	return tx.Commit()
}

type agentVersion struct {
	Version  string `json:"version"`
	Platform string `json:"platform"`
	Seen     int64  `json:"seen"`
}

func (s *Store) agentVersions(node string) ([]agentVersion, error) {
	rows, err := s.db.Query("SELECT version,platform,seen FROM agent_versions WHERE node=? ORDER BY seq DESC LIMIT 100", node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []agentVersion{}
	for rows.Next() {
		var entry agentVersion
		if err := rows.Scan(&entry.Version, &entry.Platform, &entry.Seen); err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, rows.Err()
}

func agentPlatforms(tx *sql.Tx, tool, digest string) ([]string, error) {
	if tool != p.AgentTool && tool != p.ExecutorTool {
		return nil, nil
	}
	var raw []byte
	if err := tx.QueryRow("SELECT meta FROM bundles WHERE tool=? AND digest=?", tool, digest).Scan(&raw); err != nil {
		return nil, err
	}
	var t p.Tool
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, err
	}
	if len(t.Platforms) == 0 {
		return nil, fmt.Errorf("%w：需要原生 %s 发布包", errTaskTarget, tool)
	}
	return t.Platforms, nil
}

func componentTargetReason(tool string, inv *p.Inventory, platforms []string, action string) string {
	if tool == p.ExecutorTool && (inv == nil || inv.Running == "" || action != "probe" && !slices.Contains(inv.Capabilities, action)) {
		return "请先升级 Agent 并用新版站点安装包引导执行器"
	}
	if inv == nil || inv.Platform == "" {
		return "Agent 尚未上报版本，需要先部署支持自管理的基础版"
	}
	if action == "probe" {
		return ""
	}
	if !slices.Contains(inv.Capabilities, action) {
		return "此 Agent 未启用托管升级"
	}
	if !slices.Contains(platforms, inv.Platform) {
		return "发布包缺少 " + inv.Platform + " 程序"
	}
	return ""
}

func checkTaskTarget(tx *sql.Tx, t p.Task) error {
	if t.Tool != p.AgentTool && t.Tool != p.ExecutorTool && t.Action != "update" && t.Action != "rollback" {
		return nil
	}
	inv, err := toolObservation(tx, t.Node, t.Tool)
	if err != nil {
		return err
	}
	if t.Tool == p.AgentTool || t.Tool == p.ExecutorTool {
		platforms, err := agentPlatforms(tx, t.Tool, t.Bundle)
		if err != nil {
			return err
		}
		if reason := componentTargetReason(t.Tool, inv, platforms, t.Action); reason != "" {
			return fmt.Errorf("%w，%s：%s", errTaskTarget, t.Node, reason)
		}
	}
	if inv != nil && inv.Presence == "present" {
		if reason := p.VersionActionProblem(inv.Installed, t.Version, t.Action); reason != "" {
			return fmt.Errorf("%w，%s（%s → %s）：%s", errTaskTarget, t.Node, inv.Installed, t.Version, reason)
		}
	}
	return nil
}
