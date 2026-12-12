package center

import (
	"database/sql"
	"errors"
	"net/http"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

const removedRolloutMember = "节点已删除"

var errNodeReplaced = errors.New("节点登记已变更，请刷新主机清单后重新选择")
var errInvalidRegistrations = errors.New("请重新选择目标主机")

func retireNodeCredential(tx *sql.Tx, name string) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO retired_node_credentials(node,credential)
		SELECT name,credential FROM nodes WHERE name=? AND credential<>''`, name)
	return err
}

// Check the selection inside the transaction that will write the settings or
// enqueue work. Clients that address nodes by name may omit registrations.
func checkRegistration(tx *sql.Tx, name string, expected int64) error {
	if expected == 0 {
		return nil
	}
	var current int64
	err := tx.QueryRow("SELECT COALESCE((SELECT registration FROM node_removals WHERE node=?),0)+1", name).Scan(&current)
	if err == nil && current != expected {
		return errNodeReplaced
	}
	return err
}

func checkRegistrations(tx *sql.Tx, names []string, registrations []int64) error {
	if registrations == nil {
		return nil
	}
	if len(registrations) != len(names) {
		return errInvalidRegistrations
	}
	for i, name := range names {
		if registrations[i] < 1 {
			return errInvalidRegistrations
		}
		if err := checkRegistration(tx, name, registrations[i]); err != nil {
			return err
		}
	}
	return nil
}

// The generation belongs to a name, not to a credential. Consuming an
// invitation leaves it unchanged. Only deleting this registration advances it.
func (s *Store) removeNode(name string, registration int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists bool
	var last int64
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM nodes WHERE name=?1),
		COALESCE((SELECT registration FROM node_removals WHERE node=?1),0)`, name).Scan(&exists, &last)
	if err != nil {
		return err
	}
	if !exists {
		if last == registration && last > 0 {
			return nil // The original response may have been lost.
		}
		return sql.ErrNoRows
	}
	if registration != last+1 {
		return errNodeReplaced
	}
	if err := retireNodeCredential(tx, name); err != nil {
		return err
	}
	// Keep the original task records and phase evidence. A dispatched task
	// may already be running on the machine when the credential is retired.
	if _, err = tx.Exec(`UPDATE tasks SET state=CASE state WHEN 'dispatched' THEN 'unknown' ELSE 'cancelled' END,
		result=json_set(COALESCE(CAST(result AS TEXT),'{}'),
			'$.status',CASE state WHEN 'dispatched' THEN 'unknown' ELSE 'cancelled' END,
			'$.summary',CASE state WHEN 'dispatched' THEN '节点已删除，已派发任务的结果待核对' ELSE '节点已删除，任务已取消' END)
		WHERE node=? AND state IN ('queued','dispatched','waiting-idle')`, name); err != nil {
		return err
	}
	// Stage-one previews also reserve members of the next stage, including
	// nodes for which a task has never been created.
	if _, err = tx.Exec(`DELETE FROM plans WHERE published=0 AND (
		EXISTS(SELECT 1 FROM json_each(CAST(plans.raw AS TEXT),'$.tasks') WHERE json_extract(value,'$.node')=?1)
		OR EXISTS(SELECT 1 FROM json_each(CAST(plans.raw AS TEXT),'$.rollout.members') WHERE json_extract(value,'$.node')=?1))`, name); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT OR IGNORE INTO removed_rollout_members SELECT rollout,node FROM rollout_members WHERE node=?", name); err != nil {
		return err
	}
	// An older Center must also skip this member if it resumes the rollout.
	if _, err = tx.Exec("UPDATE rollout_members SET excluded=? WHERE node=? AND excluded=''", removedRolloutMember, name); err != nil {
		return err
	}
	for _, query := range []string{
		"DELETE FROM host_status WHERE node=?",
		"DELETE FROM inventory WHERE node=?",
		"DELETE FROM installed_versions WHERE node=?",
		"DELETE FROM config_baselines WHERE node=?",
		"DELETE FROM agent_versions WHERE node=?",
		"DELETE FROM node_update_proxies WHERE node=?",
		"DELETE FROM node_extra_groups WHERE node=?",
		"DELETE FROM nodes WHERE name=?",
	} {
		if _, err = tx.Exec(query, name); err != nil {
			return err
		}
	}
	// Existing databases start at registration 1. The sequence boundary
	// distinguishes historical receipts from tasks of a new same-name node.
	if _, err = tx.Exec(`INSERT INTO node_removals(node,registration,last_task_seq)
		VALUES(?,?,(SELECT COALESCE(MAX(seq),0) FROM tasks))
		ON CONFLICT(node) DO UPDATE SET registration=excluded.registration,last_task_seq=excluded.last_task_seq`, name, registration); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) deleteNode(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name         string `json:"name"`
		Registration int64  `json:"registration"`
	}
	if err := decode(w, r, &in, 2048); err != nil {
		problem(w, http.StatusBadRequest, err)
		return
	}
	if !p.Name.MatchString(in.Name) || in.Registration < 1 {
		problem(w, http.StatusBadRequest, errors.New("请选择要删除的节点并核对登记信息"))
		return
	}
	err := s.Store.removeNode(in.Name, in.Registration)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		problem(w, http.StatusNotFound, errors.New("找不到这台主机"))
	case errors.Is(err, errNodeReplaced):
		problem(w, http.StatusConflict, err)
	case err != nil:
		problem(w, http.StatusInternalServerError, errors.New("删除节点失败"))
	default:
		s.mu.Lock()
		if peer := s.peers[in.Name]; peer != nil && peer.registration == in.Registration {
			delete(s.peers, in.Name)
			peer.cancel()
		}
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}
}
