package center

import (
	"database/sql"
	"errors"
	"net/http"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

var errUpdateProxyChanged = errors.New("这台主机的更新代理已被修改，请重新打开设置")

func (s *Store) setUpdateProxy(node string, expected, proxy p.UpdateProxy, registration int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkRegistration(tx, node, registration); err != nil {
		return err
	}
	var current p.UpdateProxy
	if err := tx.QueryRow(`SELECT COALESCE(px.url,'') FROM nodes LEFT JOIN node_update_proxies px ON px.node=nodes.name
		WHERE nodes.name=?`, node).Scan(&current); err != nil {
		return err
	}
	if current != expected {
		return errUpdateProxyChanged
	}
	if proxy == "" {
		_, err = tx.Exec("DELETE FROM node_update_proxies WHERE node=?", node)
	} else {
		_, err = tx.Exec(`INSERT INTO node_update_proxies(node,url) VALUES(?,?)
			ON CONFLICT(node) DO UPDATE SET url=excluded.url`, node, proxy)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) editUpdateProxy(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name         string         `json:"name"`
		Registration int64          `json:"registration"`
		Expected     *p.UpdateProxy `json:"expected"`
		Proxy        *p.UpdateProxy `json:"proxy"`
	}
	if err := decode(w, r, &in, 4096); err != nil {
		problem(w, 400, err)
		return
	}
	if !p.Name.MatchString(in.Name) || in.Expected == nil || in.Proxy == nil {
		problem(w, 400, errors.New("请提供节点名称、原代理和新代理"))
		return
	}
	if err := in.Proxy.Validate(); err != nil {
		problem(w, 400, err)
		return
	}
	err := s.Store.setUpdateProxy(in.Name, *in.Expected, *in.Proxy, in.Registration)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		problem(w, 404, errors.New("找不到这台主机"))
	case errors.Is(err, errUpdateProxyChanged), errors.Is(err, errNodeReplaced):
		problem(w, 409, err)
	case err != nil:
		problem(w, 500, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
