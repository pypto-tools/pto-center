package center

import (
	"bytes"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	p "github.com/pypto-tools/pto-center/protocol/v1"
)

type PublisherInfo struct {
	p.ToolPublisher
	RepositoryKey bool   `json:"repositoryKey,omitempty"`
	Fingerprint   string `json:"fingerprint"`
	State         string `json:"state"`
	Checked       int64  `json:"checked"`
	Message       string `json:"message,omitempty"`
	Version       string `json:"version,omitempty"`
	Digest        string `json:"digest,omitempty"`
	assetHash     string
	catalogCommit string
}

type publisherCheck struct {
	p.ToolPublisher
	tag           string
	catalogCommit string
}

const publisherCols = "tool,repo,key,state,checked,message,version,digest,asset_hash,repository_key,catalog_commit"

func initPublishers(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var legacy bool
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('tool_publishers'))
		AND NOT EXISTS(SELECT 1 FROM pragma_table_info('tool_publishers') WHERE name='repository_key')`).Scan(&legacy); err != nil {
		return err
	}
	if legacy {
		if _, err = tx.Exec("ALTER TABLE tool_publishers RENAME TO tool_publishers_legacy"); err != nil {
			return err
		}
	}
	// Older Center releases update publisher metadata but do not know about the
	// catalog commit. Invalidate it when such a write replaces the verified asset.
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS tool_publishers(tool TEXT PRIMARY KEY,repo TEXT NOT NULL,key BLOB NOT NULL,
		state TEXT NOT NULL DEFAULT 'pending',checked INTEGER NOT NULL DEFAULT 0,message TEXT NOT NULL DEFAULT '',
		version TEXT NOT NULL DEFAULT '',digest TEXT NOT NULL DEFAULT '',asset_hash TEXT NOT NULL DEFAULT '',
		repository_key INTEGER NOT NULL DEFAULT 0 CHECK(repository_key IN (0,1)),catalog_commit TEXT NOT NULL DEFAULT '');
		CREATE INDEX IF NOT EXISTS publisher_key ON tool_publishers(key);
		CREATE TRIGGER IF NOT EXISTS invalidate_publisher_catalog
		AFTER UPDATE OF key,repository_key,version,digest,asset_hash ON tool_publishers
		WHEN OLD.catalog_commit<>'' AND NEW.catalog_commit=OLD.catalog_commit
			AND (NEW.key,NEW.repository_key,NEW.version,NEW.digest,NEW.asset_hash)
				<>(OLD.key,OLD.repository_key,OLD.version,OLD.digest,OLD.asset_hash)
		BEGIN UPDATE tool_publishers SET catalog_commit='' WHERE tool=NEW.tool; END`); err != nil {
		return err
	}
	if legacy {
		if _, err = tx.Exec(`INSERT INTO tool_publishers(tool,repo,key,state,checked,message,version,digest,asset_hash)
			SELECT tool,repo,key,state,checked,message,version,digest,asset_hash FROM tool_publishers_legacy;
			DROP TABLE tool_publishers_legacy`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func readPublisher(row interface{ Scan(...any) error }) (PublisherInfo, error) {
	var k PublisherInfo
	err := row.Scan(&k.Tool, &k.Repository, &k.PublicKey, &k.State, &k.Checked, &k.Message, &k.Version, &k.Digest, &k.assetHash, &k.RepositoryKey, &k.catalogCommit)
	if err == nil {
		k.Fingerprint = p.Hash(k.PublicKey)
	}
	return k, err
}

func (s *Store) publishers() ([]PublisherInfo, error) {
	rows, err := s.db.Query("SELECT " + publisherCols + " FROM tool_publishers ORDER BY tool")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []PublisherInfo{}
	for rows.Next() {
		k, err := readPublisher(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, k)
	}
	return list, rows.Err()
}

func samePublisher(a, b *p.ToolPublisher) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Tool == b.Tool && strings.EqualFold(a.Repository, b.Repository) && bytes.Equal(a.PublicKey, b.PublicKey)
}

var errPublisherChanged = errors.New("工具公钥已变更，请刷新后重试")

// The browser sends only a public key. A stale tab cannot replace another
// operator's binding; retrying a previously accepted request is idempotent.
func (s *Store) setPublisher(k p.ToolPublisher, expected string, repositoryKey bool) (PublisherInfo, error) {
	k.Repository = strings.ToLower(k.Repository)
	if !p.Name.MatchString(k.Tool) || k.Tool == p.CenterTool || k.Tool == p.AgentTool || !repoName.MatchString(k.Repository) ||
		len(k.PublicKey) != ed25519.PublicKeySize || bytes.Equal(k.PublicKey, s.key) || (expected != "" && !p.Digest.MatchString(expected)) {
		return PublisherInfo{}, errors.New("请提供业务工具 ID、GitHub owner/repository 和业务发布用 Ed25519 公钥")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return PublisherInfo{}, err
	}
	defer tx.Rollback()
	current, err := readPublisher(tx.QueryRow("SELECT "+publisherCols+" FROM tool_publishers WHERE tool=?", k.Tool))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return PublisherInfo{}, err
	}
	if samePublisher(&current.ToolPublisher, &k) {
		if current.RepositoryKey != repositoryKey {
			return PublisherInfo{}, errors.New("变更发布密钥的使用范围需要登记一把新公钥")
		}
		return current, nil
	}
	if expected != current.Fingerprint || (current.Tool != "" && !strings.EqualFold(current.Repository, k.Repository)) {
		return PublisherInfo{}, errPublisherChanged
	}
	var other bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tool_publishers WHERE key=? AND tool<>?
		AND (NOT ? OR repository_key=0 OR lower(repo)<>?))`, k.PublicKey, k.Tool, repositoryKey, k.Repository).Scan(&other); err != nil {
		return PublisherInfo{}, err
	}
	if other {
		return PublisherInfo{}, errors.New("该公钥已被独立工具或其他仓库使用")
	}
	_, err = tx.Exec(`INSERT INTO tool_publishers(tool,repo,key,repository_key) VALUES(?,?,?,?) ON CONFLICT(tool) DO UPDATE SET
		key=excluded.key,repository_key=excluded.repository_key,state='pending',checked=0,message='',version='',digest='',asset_hash='',catalog_commit=''`, k.Tool, k.Repository, k.PublicKey, repositoryKey)
	if err != nil {
		return PublisherInfo{}, err
	}
	return PublisherInfo{ToolPublisher: k, RepositoryKey: repositoryKey, Fingerprint: p.Hash(k.PublicKey), State: "pending"}, tx.Commit()
}

// Existing releases retain their original signing binding. A new release of a
// bound tool must always verify with its current repository key.
func (s *Store) verifyIncoming(tx *sql.Tx, b p.Bundle, size int, check *publisherCheck) (p.Tool, error) {
	var hint struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(b.Release.Manifest, &hint); err != nil {
		return p.Tool{}, err
	}
	if hint.ID == p.AgentTool || hint.ID == p.CenterTool {
		if check != nil {
			return p.Tool{}, errors.New("仓库发布包不能指定平台组件")
		}
		return b.Verify(s.key)
	}
	if size > p.MaxBundle {
		return p.Tool{}, errors.New("bundle exceeds limit")
	}
	if check == nil {
		var meta []byte
		err := tx.QueryRow("SELECT meta FROM bundles WHERE tool=? AND version=?", hint.ID, b.Release.Version).Scan(&meta)
		if err == nil {
			var prior p.Tool
			if err = json.Unmarshal(meta, &prior); err != nil {
				return p.Tool{}, err
			}
			if prior.Publisher != nil {
				return prior.Publisher.Verify(b)
			}
			return b.Verify(s.key)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return p.Tool{}, err
		}
	}
	current, err := readPublisher(tx.QueryRow("SELECT "+publisherCols+" FROM tool_publishers WHERE tool=?", hint.ID))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return p.Tool{}, err
	}
	if check != nil {
		if !samePublisher(&current.ToolPublisher, &check.ToolPublisher) || current.RepositoryKey != (check.catalogCommit != "") {
			return p.Tool{}, errors.New("发布包的工具、仓库或登记公钥不匹配")
		}
		if !current.RepositoryKey && check.tag != b.Release.Version {
			return p.Tool{}, errors.New("发布包版本与 GitHub 标签不匹配")
		}
	}
	if current.Tool != "" {
		return current.Verify(b)
	}
	return b.Verify(s.key)
}
