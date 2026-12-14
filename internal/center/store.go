package center

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	_ "github.com/mattn/go-sqlite3"
	p "github.com/pypto-tools/pto-center/protocol/v1"
)

func Token() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
func equal(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

type Store struct {
	db  *sql.DB
	key ed25519.PublicKey
}

func Open(dir string, key ed25519.PublicKey) (*Store, error) {
	u := url.URL{Scheme: "file", Path: filepath.Join(dir, "center.sqlite")}
	db, err := sql.Open("sqlite3", u.String()+"?_journal_mode=WAL&_synchronous=FULL&_busy_timeout=5000&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
 CREATE TABLE IF NOT EXISTS web_sessions(digest TEXT PRIMARY KEY,role TEXT NOT NULL,expires INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS executor_grants(scope TEXT NOT NULL,group_name TEXT NOT NULL,PRIMARY KEY(scope,group_name));
 CREATE TABLE IF NOT EXISTS nodes(name TEXT PRIMARY KEY, invitation TEXT NOT NULL, credential TEXT NOT NULL DEFAULT '',seen INTEGER NOT NULL DEFAULT 0,group_name TEXT NOT NULL DEFAULT '');
 CREATE TABLE IF NOT EXISTS node_removals(node TEXT PRIMARY KEY,registration INTEGER NOT NULL,last_task_seq INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS retired_node_credentials(node TEXT NOT NULL,credential TEXT NOT NULL,PRIMARY KEY(node,credential));
 CREATE TABLE IF NOT EXISTS node_extra_groups(node TEXT NOT NULL,position INTEGER NOT NULL,label TEXT NOT NULL,PRIMARY KEY(node,position),UNIQUE(node,label));
 CREATE TABLE IF NOT EXISTS node_update_proxies(node TEXT PRIMARY KEY, url TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS host_status(node TEXT PRIMARY KEY,received INTEGER NOT NULL,raw BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS agent_versions(seq INTEGER PRIMARY KEY,node TEXT NOT NULL,version TEXT NOT NULL,platform TEXT NOT NULL,seen INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS agent_version_history ON agent_versions(node,seq);
 CREATE TABLE IF NOT EXISTS bundles(digest TEXT PRIMARY KEY, tool TEXT NOT NULL, version TEXT NOT NULL, raw BLOB NOT NULL, meta BLOB NOT NULL, UNIQUE(tool,version));
 CREATE TABLE IF NOT EXISTS center_changes(seq INTEGER PRIMARY KEY,id TEXT NOT NULL UNIQUE,action TEXT NOT NULL,bundle TEXT NOT NULL,target TEXT NOT NULL,previous TEXT NOT NULL,state TEXT NOT NULL,summary TEXT NOT NULL DEFAULT '');
 CREATE UNIQUE INDEX IF NOT EXISTS one_center_change ON center_changes((1)) WHERE state IN ('queued','running');
 CREATE TABLE IF NOT EXISTS inventory(node TEXT NOT NULL,tool TEXT NOT NULL,raw BLOB NOT NULL,seen INTEGER NOT NULL,PRIMARY KEY(node,tool));
 CREATE TABLE IF NOT EXISTS config_baselines(node TEXT NOT NULL,tool TEXT NOT NULL,schema_version INTEGER NOT NULL,raw BLOB NOT NULL,PRIMARY KEY(node,tool,schema_version));
 CREATE TABLE IF NOT EXISTS installed_versions(node TEXT NOT NULL,tool TEXT NOT NULL,version TEXT NOT NULL,PRIMARY KEY(node,tool));
 INSERT OR IGNORE INTO installed_versions SELECT node,tool,json_extract(CAST(raw AS TEXT),'$.installedVersion') FROM inventory
 WHERE json_extract(CAST(raw AS TEXT),'$.presence')='present' AND json_extract(CAST(raw AS TEXT),'$.installedVersion')<>'';
 INSERT OR IGNORE INTO config_baselines SELECT node,tool,json_extract(CAST(raw AS TEXT),'$.configSchemaVersion'),json_extract(CAST(raw AS TEXT),'$.config')
 FROM inventory WHERE json_extract(CAST(raw AS TEXT),'$.presence')='present' AND json_type(CAST(raw AS TEXT),'$.config')='object' AND json_extract(CAST(raw AS TEXT),'$.configSchemaVersion')>0;
 CREATE TABLE IF NOT EXISTS tasks(seq INTEGER PRIMARY KEY, id TEXT NOT NULL UNIQUE,node TEXT NOT NULL,tool TEXT NOT NULL,action TEXT NOT NULL, digest TEXT NOT NULL,raw BLOB NOT NULL,state TEXT NOT NULL,result BLOB, actor TEXT NOT NULL,created INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS dispatch ON tasks(node,state,seq);
 CREATE TABLE IF NOT EXISTS config_dependencies(task TEXT NOT NULL,field TEXT NOT NULL,predecessor TEXT NOT NULL,confirmed BLOB,PRIMARY KEY(task,field));
 CREATE INDEX IF NOT EXISTS dependency_result ON config_dependencies(predecessor);
 CREATE TABLE IF NOT EXISTS plans(id TEXT PRIMARY KEY,actor TEXT NOT NULL,raw BLOB NOT NULL,created INTEGER NOT NULL,published INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS rollouts(id TEXT PRIMARY KEY,bundle TEXT NOT NULL,first_group TEXT NOT NULL,next_group TEXT NOT NULL,created INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS rollout_members(rollout TEXT NOT NULL,node TEXT NOT NULL,stage INTEGER NOT NULL,shared INTEGER NOT NULL,excluded TEXT NOT NULL,task TEXT UNIQUE,proof TEXT,PRIMARY KEY(rollout,node));
 CREATE TABLE IF NOT EXISTS removed_rollout_members(rollout TEXT NOT NULL,node TEXT NOT NULL,PRIMARY KEY(rollout,node));
 CREATE INDEX IF NOT EXISTS rollout_node ON rollout_members(node,rollout);
 CREATE TABLE IF NOT EXISTS workflows(id TEXT PRIMARY KEY,name TEXT NOT NULL UNIQUE,revision INTEGER NOT NULL,steps BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS workflow_runs(seq INTEGER PRIMARY KEY,id TEXT NOT NULL UNIQUE,snapshot BLOB NOT NULL,nodes BLOB NOT NULL,actor TEXT NOT NULL,created INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS workflow_tasks(run TEXT NOT NULL,node TEXT NOT NULL,step INTEGER NOT NULL,task TEXT NOT NULL UNIQUE,verified INTEGER NOT NULL DEFAULT 0,note TEXT NOT NULL DEFAULT '',PRIMARY KEY(run,node,step));
 CREATE TABLE IF NOT EXISTS sources(repo TEXT NOT NULL,path TEXT NOT NULL,tool TEXT NOT NULL,revision TEXT NOT NULL,checked INTEGER NOT NULL,message TEXT NOT NULL,PRIMARY KEY(repo,path));
 `)
	if err == nil {
		err = initPublishers(db)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db, key}, nil
}
func (s *Store) Close() error { return s.db.Close() }

// Revoke retires the identity and stops queued work while preserving its audit history.
func (s *Store) Revoke(name string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := retireNodeCredential(tx, name); err != nil {
		return err
	}
	result, err := tx.Exec("UPDATE nodes SET credential='',invitation='' WHERE name=?", name)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return sql.ErrNoRows
	}
	if _, err = tx.Exec("DELETE FROM host_status WHERE node=?", name); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM inventory WHERE node=? AND tool IN (?,?)", name, p.AgentTool, p.ExecutorTool); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE tasks SET state='superseded',result=NULL WHERE node=? AND state IN ('queued','waiting-idle')", name); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE tasks SET state='unknown' WHERE node=? AND state='dispatched'", name); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) Enroll(name, invite, credential string) error {
	if !p.Name.MatchString(name) || !p.Digest.MatchString(credential) || !p.Digest.MatchString(invite) {
		return errors.New("invalid enrollment")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var existing, inv string
	if err = tx.QueryRow("SELECT credential,invitation FROM nodes WHERE name=?", name).Scan(&existing, &inv); err != nil {
		return errors.New("invalid enrollment")
	}
	hash := p.Hash([]byte(credential))
	if existing != "" {
		if equal(existing, hash) {
			return nil
		}
		return errors.New("invitation consumed")
	}
	if !equal(inv, p.Hash([]byte(invite))) {
		return errors.New("invalid enrollment")
	}
	result, err := tx.Exec(`UPDATE nodes SET credential=?2,invitation='' WHERE name=?1
		AND NOT EXISTS(SELECT 1 FROM retired_node_credentials WHERE node=?1 AND credential=?2)`, name, hash)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return errors.New("a new credential is required")
	}
	if err = queueProbes(tx, name); err != nil {
		return err
	}
	return tx.Commit()
}
func queueProbes(tx *sql.Tx, node string) error {
	rows, err := tx.Query("SELECT meta FROM bundles b WHERE tool NOT IN (?,?,?) AND rowid=(SELECT max(rowid) FROM bundles WHERE tool=b.tool)", p.AgentTool, p.CenterTool, p.ExecutorTool)
	if err != nil {
		return err
	}
	tools, err := decodeRows[p.Tool](rows)
	if err != nil {
		return err
	}
	for _, tool := range tools {
		if err = enqueue(tx, newTask(node, tool, "probe"), "inventory"); err != nil {
			return err
		}
	}
	return nil
}
func (s *Store) Auth(node, key string) bool {
	ok, _ := s.authenticate(node, key)
	return ok
}
func (s *Store) authenticate(node, key string) (bool, error) {
	var hash string
	if !p.Digest.MatchString(key) {
		return false, nil
	}
	err := s.db.QueryRow("SELECT credential FROM nodes WHERE name=?", node).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && equal(hash, p.Hash([]byte(key))), err
}
func (s *Store) saveHostStatus(node, key string, status p.HostStatus, report componentReport) error {
	raw, err := json.Marshal(status)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Checking the credential in the write also covers a concurrent revocation.
	result, err := tx.Exec(`INSERT INTO host_status(node,received,raw)
		SELECT name,?,? FROM nodes WHERE name=? AND credential=?
		ON CONFLICT(node) DO UPDATE SET received=excluded.received,raw=excluded.raw`,
		time.Now().Unix(), raw, node, p.Hash([]byte(key)))
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return sql.ErrNoRows
	}
	if (report.executor == "0" || report.executor == "1") && report.agentVersion != "" && p.Digest.MatchString(report.instance) {
		// A delayed sample from a replaced worker cannot change the capability
		// advertised by the new worker's handshake.
		inv, err := agentObservation(tx, node)
		if err != nil {
			return err
		}
		if inv != nil && inv.Running == report.agentVersion && inv.WorkerInstance == report.instance {
			if err := report.apply(inv); err != nil {
				return err
			}
			raw, err := json.Marshal(inv)
			if err != nil {
				return err
			}
			if _, err = tx.Exec("UPDATE inventory SET raw=? WHERE node=? AND tool=?", raw, node, p.AgentTool); err != nil {
				return err
			}
			if err = recordExecutorObservation(tx, node, inv); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
func (s *Store) Register(raw []byte) (p.Tool, error) {
	return s.register(raw, nil, nil)
}

// expected is the source row read before a background fetch. Use its identity
// inside the same transaction as bundle registration, automatic probes and import.
func (s *Store) register(raw []byte, source, expected *SourceRecord) (p.Tool, error) {
	return s.registerChecked(raw, source, expected, nil)
}

func (s *Store) registerChecked(raw []byte, source, expected *SourceRecord, check *publisherCheck) (p.Tool, error) {
	var bundle p.Bundle
	if len(raw) > p.MaxAgentBundle {
		return p.Tool{}, errors.New("bundle exceeds limit")
	}
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return p.Tool{}, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return p.Tool{}, err
	}
	defer tx.Rollback()
	tool, err := s.verifyIncoming(tx, bundle, len(raw), check)
	if err != nil {
		return p.Tool{}, err
	}
	if source != nil && (!strings.EqualFold(source.Repository, tool.Manifest.Source.Repository) || (expected != nil && expected.Tool != tool.Manifest.ID)) {
		return p.Tool{}, errors.New("signed tool or source repository mismatch")
	}
	if expected != nil {
		var id int64
		var revision string
		if err := tx.QueryRow("SELECT rowid,revision FROM sources WHERE repo=? AND path=?", expected.Repository, expected.Path).Scan(&id, &revision); err != nil {
			return tool, err
		}
		if id != expected.generation || revision != expected.Commit {
			return tool, errSourceChanged
		}
	}
	if err = registerBundle(tx, raw, tool); err != nil {
		return tool, err
	}
	if check != nil {
		_, err = tx.Exec("UPDATE tool_publishers SET state='verified',checked=?,message='',version=?,digest=?,asset_hash=?,catalog_commit=? WHERE tool=?",
			time.Now().Unix(), tool.Version, tool.Digest, p.Hash(raw), check.catalogCommit, tool.Manifest.ID)
		if err != nil {
			return tool, err
		}
	}
	if source != nil {
		_, err = tx.Exec("INSERT OR REPLACE INTO sources(repo,path,tool,revision,checked,message) VALUES(?,?,?,?,?,?)", source.Repository, source.Path, tool.Manifest.ID, source.Commit, time.Now().Unix(), "已同步")
		if err != nil {
			return tool, err
		}
	}
	return tool, tx.Commit()
}

func registerBundle(tx *sql.Tx, raw []byte, tool p.Tool) error {
	var id string
	var existing []byte
	err := tx.QueryRow("SELECT digest,meta FROM bundles WHERE tool=? AND version=?", tool.Manifest.ID, tool.Version).Scan(&id, &existing)
	if err == nil {
		if id != tool.Digest {
			return errors.New("version already identifies another release")
		}
		var prior p.Tool
		if err := json.Unmarshal(existing, &prior); err != nil {
			return err
		}
		if !samePublisher(prior.Publisher, tool.Publisher) {
			return errors.New("该版本已使用另一把密钥注册，请发布新版本")
		}
		if prior.MaintenanceDigest == "" && tool.MaintenanceDigest != "" {
			meta, err := json.Marshal(tool)
			if err != nil {
				return err
			}
			_, err = tx.Exec("UPDATE bundles SET meta=? WHERE digest=?", meta, id)
			return err
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	meta, err := json.Marshal(tool)
	if err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO bundles VALUES(?,?,?,?,?)", tool.Digest, tool.Manifest.ID, tool.Version, raw, meta); err != nil {
		return err
	}
	// The authenticated connection already inventories the running Agent.
	if p.PlatformTool(tool.Manifest.ID) {
		return nil
	}
	rows, err := tx.Query("SELECT name FROM nodes WHERE credential<>''")
	if err != nil {
		return err
	}
	var nodes []string
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		nodes = append(nodes, name)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, node := range nodes {
		if err = enqueue(tx, newTask(node, tool, "probe"), "inventory"); err != nil {
			return err
		}
	}
	return nil
}
func decodeRows[T any](rows *sql.Rows) ([]T, error) {
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var raw []byte
		var v T
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (s *Store) tools() ([]p.Tool, error) {
	rows, err := s.db.Query("SELECT meta FROM bundles WHERE tool<>? ORDER BY rowid DESC", p.CenterTool)
	if err != nil {
		return nil, err
	}
	return decodeRows[p.Tool](rows)
}

type Node struct {
	Name         string        `json:"name"`
	Registration int64         `json:"registration"`
	Group        string        `json:"group"`
	Groups       []string      `json:"groups"`
	Seen         int64         `json:"seen"`
	Enrolled     bool          `json:"enrolled"`
	Online       bool          `json:"online"`
	CanProxy     bool          `json:"canProxy"`
	Status       *p.HostStatus `json:"status,omitempty"`
	StatusAt     int64         `json:"statusAt,omitempty"`
	UpdateProxy  p.UpdateProxy `json:"updateProxy,omitempty"`
}
type Observation struct {
	Node           string           `json:"node"`
	Tool           string           `json:"tool"`
	Seen           int64            `json:"seen"`
	ConfigBySchema map[int]p.Values `json:"configBySchema,omitempty"`
	p.Inventory
}
type Record struct {
	p.Task
	RemovedNode bool      `json:"removedNode,omitempty"`
	Seq         int64     `json:"seq"`
	State       string    `json:"state"`
	Actor       string    `json:"actor"`
	Created     int64     `json:"created"`
	Result      *p.Result `json:"result,omitempty"`
}
type State struct {
	Publishers     []PublisherInfo `json:"publishers"`
	CenterStatus   *p.HostStatus   `json:"centerStatus,omitempty"`
	CenterStatusAt int64           `json:"centerStatusAt,omitempty"`
	Nodes          []Node          `json:"nodes"`
	Tools          []p.Tool        `json:"tools"`
	VersionOrder   map[string]int  `json:"versionOrder"`
	Inventory      []Observation   `json:"inventory"`
	Tasks          []Record        `json:"tasks"`
	MoreTasks      bool            `json:"moreTasks"`
	Rollouts       []RolloutInfo   `json:"rollouts"`
}

// Ranks let the browser compare any selected release with the current inventory using
// the server's SemVer rules. Aliases have equal rank. Unordered labels have no entry.
func versionOrder(tools []p.Tool, inventory []Observation) map[string]int {
	labels := map[string]bool{}
	for _, tool := range tools {
		labels[tool.Version] = true
		labels[tool.TargetVersion()] = true
	}
	for _, o := range inventory {
		labels[o.Installed] = true
	}
	var versions []*semver.Version
	for label := range labels {
		if version, err := semver.NewVersion(label); err == nil {
			versions = append(versions, version)
		}
	}
	slices.SortFunc(versions, (*semver.Version).Compare)
	order := make(map[string]int, len(versions))
	rank := 0
	for i, v := range versions {
		if i == 0 || !v.Equal(versions[i-1]) {
			rank++
		}
		order[v.Original()] = rank
	}
	return order
}

func (s *Store) State() (State, error) {
	out := State{Nodes: []Node{}, Inventory: []Observation{}, Tasks: []Record{}}
	var err error
	if out.Tools, err = s.tools(); err != nil {
		return out, err
	}
	if out.Publishers, err = s.publishers(); err != nil {
		return out, err
	}
	rows, err := s.db.Query(`SELECT name,` + nodeGroupsJSON + `,seen,credential<>'',COALESCE(h.received,0),h.raw,COALESCE(px.url,''),COALESCE(r.registration,0)+1
		FROM nodes LEFT JOIN host_status h ON h.node=nodes.name LEFT JOIN node_update_proxies px ON px.node=nodes.name
		LEFT JOIN node_removals r ON r.node=nodes.name ORDER BY name`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var n Node
		var raw, groups []byte
		if err = rows.Scan(&n.Name, &groups, &n.Seen, &n.Enrolled, &n.StatusAt, &raw, &n.UpdateProxy, &n.Registration); err == nil {
			err = json.Unmarshal(groups, &n.Groups)
		}
		if err == nil && raw != nil {
			err = json.Unmarshal(raw, &n.Status)
		}
		if err != nil {
			rows.Close()
			return out, err
		}
		if len(n.Groups) > 0 {
			n.Group = n.Groups[0]
		}
		out.Nodes = append(out.Nodes, n)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	rows, err = s.db.Query(`SELECT i.node,i.tool,i.raw,i.seen,
		(SELECT json_group_object(schema_version,json(CAST(b.raw AS TEXT))) FROM config_baselines b WHERE b.node=i.node AND b.tool=i.tool)
		FROM inventory i ORDER BY i.node,i.tool`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var o Observation
		var raw, baselines []byte
		if err = rows.Scan(&o.Node, &o.Tool, &raw, &o.Seen, &baselines); err == nil {
			err = json.Unmarshal(raw, &o.Inventory)
		}
		if err == nil && len(baselines) > 0 {
			err = json.Unmarshal(baselines, &o.ConfigBySchema)
		}
		if err != nil {
			rows.Close()
			return out, err
		}
		out.Inventory = append(out.Inventory, o)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	out.VersionOrder = versionOrder(out.Tools, out.Inventory)
	if out.Rollouts, err = s.listRollouts(); err == nil {
		out.Tasks, out.MoreTasks, err = s.History(0)
	}
	return out, err
}

func (s *Store) History(before int64) ([]Record, bool, error) {
	query := `SELECT t.seq,t.raw,t.state,t.actor,t.created,t.result,t.seq<=COALESCE(r.last_task_seq,0)
		FROM tasks t LEFT JOIN node_removals r ON r.node=t.node`
	var args []any
	if before > 0 {
		query += " WHERE seq < ?"
		args = append(args, before)
	}
	const pageSize = 200
	rows, err := s.db.Query(query+" ORDER BY seq DESC LIMIT ?", append(args, pageSize+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	records := []Record{}
	for rows.Next() {
		if len(records) == pageSize {
			return records, true, nil
		}
		var r Record
		var req, res []byte
		if err = rows.Scan(&r.Seq, &req, &r.State, &r.Actor, &r.Created, &res, &r.RemovedNode); err != nil {
			return nil, false, err
		}
		if err = json.Unmarshal(req, &r.Task); err != nil {
			return nil, false, err
		}
		if len(res) > 0 {
			if err = json.Unmarshal(res, &r.Result); err != nil {
				return nil, false, err
			}
			if r.Result != nil && r.State != "dispatched" {
				r.Result.Phases.CloseRunning()
			}
		}
		records = append(records, r)
	}
	return records, false, rows.Err()
}

type Selection struct {
	Bundle        string   `json:"bundle"`
	Action        string   `json:"action"`
	Nodes         []string `json:"nodes"`
	Registrations []int64  `json:"registrations,omitempty"`
	Params        p.Values `json:"params"`
	Values        p.Values `json:"values"`
}
type Plan struct {
	ID      string       `json:"id"`
	Tasks   []p.Task     `json:"tasks"`
	Rollout *RolloutStep `json:"rollout,omitempty"`
}

func newTask(node string, tool p.Tool, action string) p.Task {
	requiresExecutor := tool.Manifest.SystemActions[action] != "" || tool.Manifest.ID == p.ExecutorTool && (action == "update" || action == "rollback")
	return p.Task{ID: Token(), Node: node, Tool: tool.Manifest.ID, Bundle: tool.Digest, Version: tool.TargetVersion(),
		Action: action, SchemaVersion: tool.Manifest.ConfigSchemaVersion, RepositorySigned: tool.Publisher != nil,
		SignedMaintenanceBundle: tool.Manifest.MaintenanceProgram != "",
		RequiresExecutor:        requiresExecutor, RequireTargetVersion: action == "apply-config" && requiresExecutor}
}
func registeredTool(tx *sql.Tx, digest string) (p.Tool, error) {
	var raw []byte
	var tool p.Tool
	if err := tx.QueryRow("SELECT meta FROM bundles WHERE digest=?", digest).Scan(&raw); err != nil {
		return tool, err
	}
	err := json.Unmarshal(raw, &tool)
	return tool, err
}
func (s *Store) Preview(actor string, readOnly bool, in Selection) (Plan, error) {
	return s.preview(actor, readOnly, in, nil)
}

func (s *Store) preview(actor string, readOnly bool, in Selection, rollout *RolloutRequest) (Plan, error) {
	var plan Plan
	var raw []byte
	var tool p.Tool
	tx, err := s.db.Begin()
	if err != nil {
		return plan, err
	}
	defer tx.Rollback()
	plan.ID = Token()
	if rollout != nil {
		if readOnly {
			return plan, errors.New("administrator required")
		}
		plan.Rollout, in, err = prepareRollout(tx, *rollout, plan.ID)
		if err != nil {
			return plan, err
		}
	}
	if tool, err = registeredTool(tx, in.Bundle); err != nil {
		return plan, err
	}
	if tool.Manifest.ID == p.CenterTool {
		return plan, errors.New("中心版本只能在中心机上切换")
	}
	action, ok := tool.Manifest.Action(in.Action)
	if !ok || in.Action == "validate-config" || readOnly && action.Effect != "read" {
		return plan, errors.New("action unavailable or forbidden")
	}
	if len(in.Nodes) == 0 || len(in.Nodes) > 500 || len(in.Nodes) > 1 && !action.Batch {
		return plan, errors.New("invalid selection or action does not support batching")
	}
	if err = checkRegistrations(tx, in.Nodes, in.Registrations); err != nil {
		return plan, err
	}
	if in.Params == nil {
		in.Params = p.Values{}
	}
	schema := action.Input
	if schema == nil {
		schema = p.ClosedInput()
	}
	if err = p.Validate(schema, in.Params); err != nil {
		return plan, err
	}
	if (in.Action == "apply-config") != (len(in.Values) > 0) {
		return plan, errors.New("select configuration fields only for apply-config")
	}
	seen := map[string]bool{}
	for _, node := range in.Nodes {
		if seen[node] {
			return plan, errors.New("duplicate node")
		}
		seen[node] = true
		var exists int
		if err = tx.QueryRow("SELECT 1 FROM nodes WHERE name=? AND credential<>''", node).Scan(&exists); err != nil {
			return plan, fmt.Errorf("%s is not enrolled", node)
		}
		t := newTask(node, tool, in.Action)
		if t.Action == p.Adopt && tool.Manifest.SupportsAdoption() {
			inv, err := toolObservation(tx, node, t.Tool)
			if err != nil {
				return plan, err
			}
			t.Adoption = inv.AdoptionTarget()
			if t.Adoption == nil {
				return plan, fmt.Errorf("%s 缺少可接管的安装记录，请刷新盘点并检查接管条件", node)
			}
		}
		if err = s.checkExecutorGrant(tx, tool, t); err != nil {
			return plan, err
		}
		if err = checkTaskTarget(tx, t); err != nil {
			return plan, err
		}
		t.Params = in.Params
		if len(in.Values) > 0 {
			config, err := configBaseline(tx, t)
			if err != nil {
				return plan, err
			}
			if err = prepareConfigTask(&t, tool, config, in.Values); err != nil {
				return plan, fmt.Errorf("%s: %w", node, err)
			}
		}
		plan.Tasks = append(plan.Tasks, t)
	}
	raw, err = json.Marshal(plan)
	if err != nil {
		return plan, err
	}
	now := time.Now().Unix()
	if _, err = tx.Exec("DELETE FROM plans WHERE created<?", now-86400); err != nil {
		return plan, err
	}
	_, err = tx.Exec("INSERT INTO plans(id,actor,raw,created) VALUES(?,?,?,?)", plan.ID, actor, raw, now)
	if err != nil {
		return plan, err
	}
	return plan, tx.Commit()
}
func (s *Store) Publish(actor, id string) (Plan, error) {
	var plan Plan
	tx, err := s.db.Begin()
	if err != nil {
		return plan, err
	}
	defer tx.Rollback()
	var raw []byte
	var done int
	var created int64
	if err = tx.QueryRow("SELECT raw,published,created FROM plans WHERE id=? AND actor=?", id, actor).Scan(&raw, &done, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return plan, errors.New("发布预览已失效，请重新预览")
		}
		return plan, err
	}
	if err = json.Unmarshal(raw, &plan); err != nil {
		return plan, err
	}
	if done == 1 {
		return plan, nil
	}
	if time.Now().Unix()-created > 900 {
		return plan, errors.New("preview expired")
	}
	if plan.Rollout != nil {
		if err = claimRollout(tx, plan); err != nil {
			return plan, err
		}
	}
	var tool p.Tool
	for _, t := range plan.Tasks {
		if t.RequiresExecutor {
			if tool.Digest != t.Bundle {
				if tool, err = registeredTool(tx, t.Bundle); err != nil {
					return plan, err
				}
			}
			if err = s.checkExecutorGrant(tx, tool, t); err != nil {
				return plan, err
			}
		}
		if err = checkTaskTarget(tx, t); err != nil {
			return plan, err
		}
		if t.Action == "apply-config" {
			current, err := configBaseline(tx, t)
			if err != nil {
				return plan, err
			}
			for field := range t.Values {
				if !sameField(current, t.Expected, field) {
					return plan, fmt.Errorf("%s: %s 的配置已变化，请重新预览", t.Node, field)
				}
			}
		}
		if err = enqueue(tx, t, actor); err != nil {
			return plan, err
		}
	}
	if _, err = tx.Exec("UPDATE plans SET published=1 WHERE id=?", id); err != nil {
		return plan, err
	}
	return plan, tx.Commit()
}
func configBaseline(tx *sql.Tx, t p.Task) (p.Values, error) {
	var raw []byte
	err := tx.QueryRow("SELECT raw FROM config_baselines WHERE node=? AND tool=? AND schema_version=?", t.Node, t.Tool, t.SchemaVersion).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%s: no compatible configuration baseline; refresh inventory", t.Node)
	}
	if err != nil {
		return nil, err
	}
	var cfg p.Values
	err = json.Unmarshal(raw, &cfg)
	return cfg, err
}
func sameField(a, b p.Values, field string) bool {
	x, ok := a[field]
	y, found := b[field]
	return ok == found && p.Same(x, y)
}
func prepareConfigTask(t *p.Task, tool p.Tool, baseline, values p.Values) error {
	if baseline == nil {
		return errors.New("缺少对应版本的配置盘点")
	}
	candidate := maps.Clone(baseline)
	t.Expected = p.Values{}
	t.Values = values
	for key, value := range values {
		if _, ok := p.Props(tool.Schema)[key]; !ok {
			return fmt.Errorf("unknown field %q", key)
		}
		if old, ok := baseline[key]; ok {
			t.Expected[key] = old
		}
		candidate[key] = value
	}
	return p.Validate(tool.Schema, candidate)
}
func enqueue(tx *sql.Tx, t p.Task, actor string) error {
	// Bound both the reviewed task and every possible baseline from pending writes.
	largest := p.Values{}
	for key, value := range t.Expected {
		largest[key] = value
	}
	if t.Action == "apply-config" || t.Action == "update" {
		if err := coalescePending(tx, t, largest); err != nil {
			return err
		}
	}
	return insertQueuedTask(tx, t, actor, largest)
}

func insertQueuedTask(tx *sql.Tx, t p.Task, actor string, largest p.Values) error {
	r, err := tx.Exec("INSERT INTO tasks(id,node,tool,action,digest,raw,state,actor,created) VALUES(?,?,?,?,?,?,'queued',?,?)", t.ID, t.Node, t.Tool, t.Action, t.Bundle, []byte("{}"), actor, time.Now().Unix())
	if err != nil {
		return err
	}
	if t.Action == "apply-config" {
		if t.Revision, err = r.LastInsertId(); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	upper := t
	upper.Expected = largest
	bound, err := json.Marshal(upper)
	if err != nil {
		return err
	}
	if !p.FitsFrame(bound, p.MaxTaskBytes) {
		return fmt.Errorf("%s: task exceeds wire limit", t.Node)
	}
	_, err = tx.Exec("UPDATE tasks SET raw=? WHERE id=?", raw, t.ID)
	return err
}

// Walk backwards so a still-needed intermediate write keeps all its prerequisites.
// An intervening different action or bundle is a barrier: it may observe that version or configuration.
func coalescePending(tx *sql.Tx, t p.Task, largest p.Values) error {
	// A named workflow has its own reviewed order and receipts. Ordinary writes
	// may coalesce only with other ordinary tasks after that workflow operation.
	rows, err := tx.Query(`SELECT raw FROM tasks WHERE node=?1 AND tool=?2 AND state IN ('queued','dispatched','waiting-idle')
		AND seq>COALESCE((SELECT MAX(t.seq) FROM tasks t JOIN workflow_tasks w ON w.task=t.id
			WHERE t.node=?1 AND t.tool=?2 AND t.state IN ('queued','dispatched')),0) ORDER BY seq DESC`, t.Node, t.Tool)
	if err != nil {
		return err
	}
	pending, err := decodeRows[p.Task](rows)
	if err != nil {
		return err
	}
	retained := make(map[string]bool)
	audit, _ := json.Marshal(p.Result{Status: "superseded", Summary: "被后续发布替代", Data: map[string]string{"replacementTaskId": t.ID}})
	for _, prev := range pending {
		if prev.Action != t.Action || (t.Action == "apply-config" && prev.Bundle != t.Bundle) {
			break
		}
		removable := true
		for field := range prev.Values {
			if _, selected := t.Values[field]; !selected || retained[field] {
				removable = false
				break
			}
		}
		if removable {
			changed, err := tx.Exec("UPDATE tasks SET state='superseded',result=? WHERE id=? AND state='queued'", audit, prev.ID)
			if err != nil {
				return err
			}
			count, err := changed.RowsAffected()
			if err != nil {
				return err
			}
			removable = count == 1
		}
		for field, value := range prev.Values {
			if removable {
				continue
			}
			if _, selected := t.Values[field]; selected {
				if !retained[field] {
					expected, err := predecessorBaseline(tx, prev, field)
					if err != nil {
						return err
					}
					if !sameField(t.Expected, expected, field) {
						return fmt.Errorf("%s: %s 有不同基线的待处理任务，请重新预览", t.Node, field)
					}
					if _, err := tx.Exec("INSERT INTO config_dependencies(task,field,predecessor) VALUES(?,?,?)", t.ID, field, prev.ID); err != nil {
						return err
					}
				}
				candidate, _ := json.Marshal(value)
				current, exists := largest[field]
				baseline, _ := json.Marshal(current)
				if !exists || len(candidate) > len(baseline) {
					largest[field] = value
				}
			}
			retained[field] = true
		}
	}
	return nil
}
func predecessorBaseline(tx *sql.Tx, task p.Task, field string) (p.Values, error) {
	var raw []byte
	err := tx.QueryRow("SELECT confirmed FROM config_dependencies WHERE task=? AND field=?", task.ID, field).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || err == nil && raw == nil {
		return task.Expected, nil
	}
	if err != nil {
		return nil, err
	}
	var baseline p.Values
	err = json.Unmarshal(raw, &baseline)
	return baseline, err
}

const nodeRegistration = `SELECT COALESCE(r.registration,0)+1 FROM nodes n
	LEFT JOIN node_removals r ON r.node=n.name WHERE n.name=? AND n.credential=?`

type dispatchPeer struct {
	registration                                      int64
	credentialHash                                    string
	publishers, proxy, executorUpdates, signedBundles bool
	idleWait                                          bool
}

func (s *Store) next(ctx context.Context, node string) (p.Task, error) {
	return s.nextForAgent(ctx, node, dispatchPeer{publishers: true, proxy: true, executorUpdates: true, signedBundles: true, idleWait: true})
}

func (s *Store) nextForAgent(ctx context.Context, node string, peer dispatchPeer) (p.Task, error) {
	var t p.Task
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return t, err
	}
	defer tx.Rollback()
	if peer.registration > 0 {
		var current int64
		err := tx.QueryRow(nodeRegistration, node, peer.credentialHash).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) || err == nil && current != peer.registration {
			return t, errNodeReplaced
		}
		if err != nil {
			return t, err
		}
	}
	for {
		var raw []byte
		var state string
		// Resume the in-flight receipt first, even if a previous wait has since
		// come due. A wait only serializes changes to the same tool.
		err = tx.QueryRow(`SELECT raw,state FROM tasks t WHERE node=? AND state IN ('queued','waiting-idle','dispatched') AND (
			state='dispatched' OR
			(state='waiting-idle' AND json_extract(CAST(result AS TEXT),'$.retryAt')<=?) OR
			(state='queued' AND (action IN ('probe','read-config') OR NOT EXISTS (
				SELECT 1 FROM tasks w WHERE w.node=t.node AND w.tool=t.tool AND w.state='waiting-idle' AND w.seq<t.seq)
				OR (action LIKE 'custom.%' AND EXISTS (
					SELECT 1 FROM bundles b, json_each(CAST(b.meta AS TEXT),'$.manifest.actions') a
					WHERE b.digest=t.digest AND json_extract(a.value,'$.id')=t.action AND json_extract(a.value,'$.effect')='read')))))
			ORDER BY state='dispatched' DESC,seq LIMIT 1`, node, time.Now().Unix()).Scan(&raw, &state)
		if errors.Is(err, sql.ErrNoRows) {
			if err = tx.Commit(); err != nil {
				return t, err
			}
			return t, sql.ErrNoRows
		}
		if err != nil {
			return t, err
		}
		t = p.Task{}
		if err = json.Unmarshal(raw, &t); err != nil {
			return t, err
		}
		var rejected p.Result
		// Freeze the node setting on first dispatch. Replays and the independent
		// executor must agree on the same task even if the setting has changed.
		if state == "queued" && !p.PlatformTool(t.Tool) {
			if err = tx.QueryRow("SELECT COALESCE((SELECT url FROM node_update_proxies WHERE node=?),'')", node).Scan(&t.UpdateProxy); err != nil {
				return t, err
			}
		}
		if t.UpdateProxy != "" && !peer.proxy {
			rejected = p.Result{Status: "failed", Summary: "请先升级此节点的 Agent，再执行使用更新代理的工具任务"}
			if state == "dispatched" {
				rejected.Status = "unknown"
			}
		}
		if t.RepositorySigned && !peer.publishers {
			rejected = p.Result{Status: "failed", Summary: "请先升级 Agent，再派发使用仓库密钥的工具版本"}
			if state == "dispatched" {
				rejected.Status = "unknown"
			}
		}
		// An in-flight executor can be briefly absent, or already running
		// the requested version. Let its independent updater replay the receipt.
		var targetErr error
		if (state == p.WaitingIdle || t.Adoption != nil) && !peer.idleWait {
			targetErr = fmt.Errorf("%w：请先升级支持接管与等待空闲的 Agent", errTaskTarget)
		} else if t.SignedMaintenanceBundle && !peer.signedBundles {
			targetErr = fmt.Errorf("%w：请先升级 Agent，再派发包含签名维护程序的发布包", errTaskTarget)
		} else if t.Tool == p.ExecutorTool && !peer.executorUpdates {
			targetErr = fmt.Errorf("%w：此 Agent 不支持执行器升级", errTaskTarget)
		} else if !(t.Tool == p.ExecutorTool && state == "dispatched") {
			targetErr = checkTaskTarget(tx, t)
		}
		if err := targetErr; err != nil {
			if !errors.Is(err, errTaskTarget) {
				return t, err
			}
			rejected = p.Result{Status: "failed", Summary: err.Error()}
			if state == "dispatched" {
				rejected.Status = "unknown"
			}
		}
		if state != "dispatched" && t.RequiresExecutor {
			tool, err := registeredTool(tx, t.Bundle)
			if err != nil {
				return t, err
			}
			if err = s.checkExecutorGrant(tx, tool, t); err != nil {
				var denied executorDenied
				if !errors.As(err, &denied) {
					return t, err
				}
				rejected = p.Result{Status: "failed", Summary: denied.Error()}
			}
		}
		if state == "queued" && t.Action == "apply-config" {
			if t.RequireTargetVersion {
				var current bool
				err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM inventory WHERE node=? AND tool=?
					AND json_extract(CAST(raw AS TEXT),'$.presence')='present'
					AND json_extract(CAST(raw AS TEXT),'$.installedVersion')=? AND json_extract(CAST(raw AS TEXT),'$.runningVersion')=?)`, t.Node, t.Tool, t.Version, t.Version).Scan(&current)
				if err != nil {
					return t, err
				}
				if !current {
					rejected = p.Result{Status: "conflict", Summary: "该主机的工具版本与配置目标不符"}
				}
			}
			confirmed, err := dispatchBaseline(tx, &t)
			if err != nil {
				return t, err
			}
			if !confirmed {
				rejected = p.Result{Status: "conflict", Summary: "前序写入缺少回读证据，请重新盘点并预览"}
			}
		}
		raw, err = json.Marshal(t)
		if err != nil {
			return t, err
		}
		if !p.FitsFrame(raw, p.MaxTaskBytes) {
			rejected = p.Result{Status: "failed", Summary: "任务超出传输上限，请重新预览"}
			if state == "dispatched" {
				rejected.Status = "unknown"
			}
		}
		if rejected.Status != "" {
			result, _ := json.Marshal(rejected)
			if _, err = tx.Exec("UPDATE tasks SET result=?,state=? WHERE id=?", result, rejected.Status, t.ID); err != nil {
				return t, err
			}
			continue
		}
		if _, err = tx.Exec(`UPDATE tasks SET state='dispatched',raw=?,
			result=CASE WHEN state='waiting-idle' THEN NULL ELSE result END WHERE id=?`, raw, t.ID); err != nil {
			return t, err
		}
		return t, tx.Commit()
	}
}

func dispatchBaseline(tx *sql.Tx, t *p.Task) (bool, error) {
	rows, err := tx.Query("SELECT field,confirmed FROM config_dependencies WHERE task=?", t.ID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var field string
		var raw []byte
		if err := rows.Scan(&field, &raw); err != nil {
			return false, err
		}
		// Per-node FIFO guarantees that every predecessor is now terminal.
		if raw == nil {
			return false, nil
		}
		var confirmed p.Values
		if err = json.Unmarshal(raw, &confirmed); err != nil {
			return false, err
		}
		if value, ok := confirmed[field]; ok {
			if t.Expected == nil {
				t.Expected = p.Values{}
			}
			t.Expected[field] = value
		} else {
			delete(t.Expected, field)
		}
	}
	return true, rows.Err()
}

// Persist a task's phases together with its visible result. The final reply
// normally contains a full snapshot. An interrupted Agent can return only an
// unknown final result, so retain any evidence previously received by the Center.
func writeTaskResult(tx *sql.Tx, t p.Task, res *p.Result, state string) error {
	if !res.Phases.Valid() || t.Action != "install" && len(res.Phases) != 0 {
		return errors.New("invalid task phases")
	}
	if t.Action == "install" {
		var previous []byte
		if err := tx.QueryRow(`SELECT json_extract(CAST(result AS TEXT),'$.phases') FROM tasks
			WHERE id=? AND node=? AND state='dispatched'`, t.ID, t.Node).Scan(&previous); err != nil {
			return err
		}
		if len(previous) != 0 {
			var phases p.InstallPhases
			if err := json.Unmarshal(previous, &phases); err != nil {
				return err
			}
			for name, phase := range res.Phases {
				phases[name] = phase
			}
			res.Phases = phases
		}
		if state != "dispatched" {
			res.Phases.CloseRunning()
		}
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return err
	}
	changed, err := tx.Exec("UPDATE tasks SET state=?,result=? WHERE id=? AND node=? AND state='dispatched'", state, raw, t.ID, t.Node)
	if err != nil {
		return err
	}
	n, err := changed.RowsAffected()
	if err != nil || n != 1 {
		return errors.New("task is no longer active")
	}
	return nil
}

// Once dispatched, cancellation must lose the race to the local executor.
func (s *Store) cancelWait(id string) error {
	if !p.Digest.MatchString(id) {
		return errors.New("无效的任务 ID")
	}
	result, err := s.db.Exec(`UPDATE tasks SET state='cancelled',
		result='{"status":"cancelled","summary":"管理员已取消等待，未执行变更"}'
		WHERE id=? AND state='waiting-idle'`, id)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 1 {
		return err
	}
	var cancelled bool
	if err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM tasks WHERE id=? AND state='cancelled')", id).Scan(&cancelled); err != nil {
		return err
	}
	if !cancelled {
		return errors.New("任务已不在等待空闲状态，请刷新后核对")
	}
	return nil
}

func (s *Store) progress(t p.Task, res p.Result) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeTaskResult(tx, t, &res, "dispatched"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) finish(t p.Task, r p.Reply) error {
	if r.ID != t.ID || (!p.Final(r.Result.Status) && r.Result.Status != p.WaitingIdle) {
		return errors.New("invalid task result")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r.Result.RetryAt = 0
	if t.Adoption != nil && r.Result.Status == "succeeded" && !t.Adoption.Verified(r.Inventory, t.Version) {
		r.Result = p.Result{Status: "unknown", Summary: "接管后未核实受管状态及实际版本"}
	}
	if r.Result.Status == p.WaitingIdle {
		tool, err := registeredTool(tx, t.Bundle)
		if err != nil {
			return err
		}
		action, ok := tool.Manifest.Action(t.Action)
		if !ok || p.PlatformTool(t.Tool) || !action.CanWaitForIdle() || r.Result.Summary == "" {
			return errors.New("invalid idle wait")
		}
		r.Result.RetryAt = time.Now().Add(time.Minute).Unix()
	}
	if t.Tool == p.AgentTool {
		// A replayed journal cannot overwrite the version of the process on
		// this authenticated connection.
		if r.Inventory, err = agentObservation(tx, t.Node); err != nil {
			return err
		}
		if t.Action != "probe" && (r.Result.Status == "succeeded" || r.Result.Status == "skipped") &&
			(r.Inventory == nil || r.Inventory.Running != t.Version) {
			r.Result = p.Result{Status: "unknown", Summary: "重新连接的 Agent 未报告目标版本"}
		}
	}
	if t.Tool == p.ExecutorTool && t.Action != "probe" && (r.Result.Status == "succeeded" || r.Result.Status == "skipped") &&
		(r.Inventory == nil || r.Inventory.Presence != "present" || r.Inventory.Installed != t.Version || r.Inventory.Running != t.Version) {
		r.Result = p.Result{Status: "unknown", Summary: "未收到执行器目标运行版本的回读"}
	}
	if err = writeTaskResult(tx, t, &r.Result, r.Result.Status); err != nil {
		return err
	}
	if r.Inventory != nil {
		if !slices.Contains([]string{"present", "absent", "unknown"}, r.Inventory.Presence) {
			return errors.New("invalid inventory")
		}
		if t.Action == "apply-config" && r.Result.Status == "unknown" {
			// On a timeout the agent may only have the pre-write observation.
			observed := *r.Inventory
			observed.Config, observed.SchemaVersion = nil, 0
			r.Inventory = &observed
		}
		if err = recordBaseline(tx, t, *r.Inventory); err != nil {
			return err
		}
		raw, err := json.Marshal(r.Inventory)
		if err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT OR REPLACE INTO inventory VALUES(?,?,?,?)", t.Node, t.Tool, raw, time.Now().Unix()); err != nil {
			return err
		}
		if err = recordRolloutProof(tx, t, r); err != nil {
			return err
		}
	} else if t.Action == "apply-config" {
		// The result may have been recovered from a journal or trimmed to fit the wire.
		if _, err = tx.Exec("DELETE FROM config_baselines WHERE node=? AND tool=? AND schema_version=?", t.Node, t.Tool, t.SchemaVersion); err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE inventory SET raw=json_remove(CAST(raw AS TEXT),'$.config','$.configSchemaVersion')
			WHERE node=? AND tool=? AND json_extract(CAST(raw AS TEXT),'$.configSchemaVersion')=?`, t.Node, t.Tool, t.SchemaVersion); err != nil {
			return err
		}
	}
	if t.Action == "apply-config" && r.Inventory != nil && r.Inventory.Presence == "present" && r.Inventory.SchemaVersion == t.SchemaVersion && r.Inventory.Config != nil {
		var evidence p.Values
		switch r.Result.Status {
		case "succeeded", "pending-activation":
			evidence = t.Values
		case "failed", "skipped":
			evidence = t.Expected
		default:
			return tx.Commit()
		}
		for field := range t.Values {
			if !sameField(evidence, r.Inventory.Config, field) {
				continue
			}
			confirmed := p.Values{}
			if v, ok := r.Inventory.Config[field]; ok {
				confirmed[field] = v
			}
			data, err := json.Marshal(confirmed)
			if err != nil {
				return err
			}
			if _, err = tx.Exec("UPDATE config_dependencies SET confirmed=? WHERE predecessor=? AND field=?", data, t.ID, field); err != nil {
				return err
			}
		}
	}
	if t.Action == "install" || t.RequireTargetVersion && t.Action == "apply-config" {
		if err := finishWorkflowStep(tx, t, r); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func recordBaseline(tx *sql.Tx, t p.Task, o p.Inventory) error {
	if o.Presence != "present" {
		if _, err := tx.Exec("DELETE FROM installed_versions WHERE node=? AND tool=?", t.Node, t.Tool); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM config_baselines WHERE node=? AND tool=?", t.Node, t.Tool)
		return err
	}
	if o.Installed != "" {
		_, err := tx.Exec(`DELETE FROM config_baselines WHERE node=? AND tool=? AND NOT EXISTS(
			SELECT 1 FROM installed_versions WHERE node=? AND tool=? AND version=?)`, t.Node, t.Tool, t.Node, t.Tool, o.Installed)
		if err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT OR REPLACE INTO installed_versions VALUES(?,?,?)", t.Node, t.Tool, o.Installed); err != nil {
			return err
		}
	}
	if o.Config == nil || o.SchemaVersion == 0 {
		_, err := tx.Exec("DELETE FROM config_baselines WHERE node=? AND tool=? AND schema_version=?", t.Node, t.Tool, t.SchemaVersion)
		return err
	}
	raw, err := json.Marshal(o.Config)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT OR REPLACE INTO config_baselines VALUES(?,?,?,?)", t.Node, t.Tool, o.SchemaVersion, raw)
	return err
}
