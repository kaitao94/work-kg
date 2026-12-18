package sessions

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kaitao94/work-kg/store"
)

// Find 列出 ~/.claude/projects/*/ 下的顶层会话文件（子目录里的子 agent 记录不收）。
func Find(projectsDir string) ([]string, error) {
	return filepath.Glob(filepath.Join(projectsDir, "*", "*.jsonl"))
}

// RepoName 是一个会话在图里的来源名，重建时按它整体清掉重写。
func RepoName(id string) string { return "sess:" + id }

// Build 把会话与抽取结果转成节点与边。mentions 把文本映射到代码节点 ID（可为 nil）。
func Build(s *Session, items []Item, mentions func(string) []string) ([]store.Node, []store.Edge) {
	sid := "session:" + s.ID
	nodes := []store.Node{{
		ID: sid, Kind: "session", Name: s.Title(), Repo: RepoName(s.ID), File: s.Path,
		Text: fmt.Sprintf("cwd=%s start=%s", s.Cwd, s.Start),
	}}
	var edges []store.Edge
	for i, it := range items {
		it.Line = s.nearestLine(it.Line)
		id := fmt.Sprintf("decision:%s:%d", s.ID, i)
		ev := fmt.Sprintf("%s:%d", s.Path, it.Line)
		nodes = append(nodes, store.Node{
			ID: id, Kind: it.Kind, Name: it.Topic, Repo: RepoName(s.ID), File: s.Path, Line: it.Line,
			Text: it.Topic + "：" + it.Text,
		})
		edges = append(edges, store.Edge{Src: id, Dst: sid, Kind: "DECIDED_IN", Evidence: ev})
		if mentions != nil {
			for _, target := range mentions(it.Text) {
				edges = append(edges, store.Edge{Src: id, Dst: target, Kind: "MENTIONS", Evidence: ev})
			}
		}
	}
	return nodes, edges
}

// nearestLine 把模型给的行号校正到会话里真实存在的消息行（模型可能给 0 或编出不存在的行号），
// 取距离最近的一条，保证证据能回到原文。
func (s *Session) nearestLine(line int) int {
	best, bestDist := 0, -1
	for _, m := range s.Msgs {
		d := m.Line - line
		if d < 0 {
			d = -d
		}
		if bestDist < 0 || d < bestDist {
			best, bestDist = m.Line, d
		}
	}
	return best
}

// LoadEnv 读 KEY=VALUE 形式的 env 文件（允许 export 前缀与引号），只返回请求的键。
func LoadEnv(path string, keys ...string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	want := map[string]bool{}
	for _, k := range keys {
		want[k] = true
	}
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sc.Text()), "export "))
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") || !want[strings.TrimSpace(k)] {
			continue
		}
		out[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
	}
	for _, k := range keys {
		if out[k] == "" {
			return nil, fmt.Errorf("%s: missing %s", path, k)
		}
	}
	return out, sc.Err()
}

// CacheEntry 记一个会话文件上次抽取时的大小与修改时间（未变就跳过），以及已抽到的字节偏移与该前缀的哈希（只追加时只抽尾段）。
// Items 是该会话累计的全部条目：尾段抽出的接在后面，Build 按下标编节点 id，旧条目 id 不变。
type CacheEntry struct {
	Size       int64  `json:"size"`
	Mtime      int64  `json:"mtime"`
	Offset     int64  `json:"offset,omitempty"`      // 已抽到的最后一个完整行末尾；0 = 旧版缓存（按 Size 处理）
	PrefixHash string `json:"prefix_hash,omitempty"` // sha256(文件[:Offset])，对不上 = 被改写，整段重抽
	Items      []Item `json:"items"`
}

// Cache 是 path -> CacheEntry 的本地缓存文件。
type Cache map[string]CacheEntry

func LoadCache(p string) Cache {
	c := Cache{}
	if b, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	return c
}

func (c Cache) Save(p string) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
