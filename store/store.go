// Package store 是工作知识图谱的本地 SQLite 存储。
//
// 节点 ID 约定（全局唯一、可读、重建后稳定）：
//
//	go:<包路径>.<接收者>.<方法>   Go 方法（带接收者，避免同包同名方法合并）
//	go:<包路径>.<函数>            Go 函数
//	route:<服务>:<路径>           HTTP 路由（路径含服务端完整前缀）
//	table:<表名>                  数据库表（小写）
//	doc:<相对路径>                文档文件
//	decision:<会话>:<序号>        会话里抽出的决策/结论
//	chat:<日期>:<会话哈希8位>:<序号>  每日聊天抽出的条目（kind=chatitem，来源 chats-<日期>）
package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// Node 是图中的一个实体。
type Node struct {
	ID   string
	Kind string // func / method / interface / struct / route / table / doc / decision
	Name string // 短名，用于搜索
	Repo string // 所属仓或来源（如 dev-notes、claude-sessions）
	File string // 相对文件路径或来源链接
	Line int
	Text string // 文档正文摘要 / 决策内容；代码节点为签名
}

// Edge 是两个节点之间的一条有向关系。
type Edge struct {
	Src, Dst string
	Kind     string // CALLS / IMPLEMENTS / HANDLES / HTTP_CALL / CROSS_HTTP / USES_TABLE / MENTIONS / DECIDED_IN
	Evidence string // 证据位置 文件:行，查询结果据此回到原文
}

// Store 包装 SQLite 连接。
type Store struct{ DB *sql.DB }

// DefaultPath 返回数据库默认位置（不在工具仓内，抽取数据只留本机）。
func DefaultPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "work-kg", "kg.db")
}

const schema = `
CREATE TABLE IF NOT EXISTS nodes (
  id   TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  name TEXT NOT NULL,
  repo TEXT NOT NULL DEFAULT '',
  file TEXT NOT NULL DEFAULT '',
  line INTEGER NOT NULL DEFAULT 0,
  text TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS nodes_name ON nodes(name);
CREATE INDEX IF NOT EXISTS nodes_repo ON nodes(repo);
CREATE TABLE IF NOT EXISTS edges (
  src      TEXT NOT NULL,
  dst      TEXT NOT NULL,
  kind     TEXT NOT NULL,
  repo     TEXT NOT NULL DEFAULT '',
  evidence TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (src, dst, kind)
);
CREATE INDEX IF NOT EXISTS edges_dst ON edges(dst, kind);
CREATE VIRTUAL TABLE IF NOT EXISTS nodes_fts USING fts5(id UNINDEXED, name, text, tokenize='trigram');
`

// Open 打开（必要时创建）数据库。
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create db dir: %w", err)
	}
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("init schema: %w", err)
	}
	return &Store{DB: db}, nil
}

// ClearRepo 删除某个来源的全部节点与边（幂等）。
func (s *Store) ClearRepo(repo string) error {
	return s.Replace(repo, nil, nil)
}

// Replace 在同一个事务里清掉某来源旧数据并写入新数据：写失败时整体回滚，旧数据不丢。
func (s *Store) Replace(repo string, nodes []Node, edges []Edge) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []string{
		`DELETE FROM nodes_fts WHERE id IN (SELECT id FROM nodes WHERE repo = ?)`,
		`DELETE FROM nodes WHERE repo = ?`,
		`DELETE FROM edges WHERE repo = ?`,
	}
	for _, q := range stmts {
		if _, err := tx.Exec(q, repo); err != nil {
			return fmt.Errorf("clear repo %s: %w", repo, err)
		}
	}
	if err := writeTx(tx, repo, nodes, edges); err != nil {
		return err
	}
	return tx.Commit()
}

// Write 在一个事务里写入某来源的节点和边（同 ID 覆盖）。
func (s *Store) Write(repo string, nodes []Node, edges []Edge) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeTx(tx, repo, nodes, edges); err != nil {
		return err
	}
	return tx.Commit()
}

func writeTx(tx *sql.Tx, repo string, nodes []Node, edges []Edge) error {
	insN, err := tx.Prepare(`INSERT OR REPLACE INTO nodes(id,kind,name,repo,file,line,text) VALUES(?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	delF, err := tx.Prepare(`DELETE FROM nodes_fts WHERE id = ?`)
	if err != nil {
		return err
	}
	insF, err := tx.Prepare(`INSERT INTO nodes_fts(id,name,text) VALUES(?,?,?)`)
	if err != nil {
		return err
	}
	insE, err := tx.Prepare(`INSERT OR IGNORE INTO edges(src,dst,kind,repo,evidence) VALUES(?,?,?,?,?)`)
	if err != nil {
		return err
	}
	for _, n := range nodes {
		r := n.Repo
		if r == "" {
			r = repo
		}
		if _, err := insN.Exec(n.ID, n.Kind, n.Name, r, n.File, n.Line, n.Text); err != nil {
			return fmt.Errorf("insert node %s: %w", n.ID, err)
		}
		if _, err := delF.Exec(n.ID); err != nil {
			return err
		}
		if _, err := insF.Exec(n.ID, n.Name, n.Text); err != nil {
			return fmt.Errorf("insert fts %s: %w", n.ID, err)
		}
	}
	for _, e := range edges {
		if _, err := insE.Exec(e.Src, e.Dst, e.Kind, repo, e.Evidence); err != nil {
			return fmt.Errorf("insert edge %s->%s: %w", e.Src, e.Dst, err)
		}
	}
	return nil
}
