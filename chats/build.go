package chats

import (
	"fmt"
	"path"
	"strings"

	"github.com/kaitao94/work-kg/people"
	"github.com/kaitao94/work-kg/store"
)

// NodeKind 是聊天条目的节点类型。不复用会话层的 decision / todo / conclusion：
// 聊天多出 waiting / question 两类，且 people.Mentions 按 kind 在正文里找人名，
// 混进去会让 kg people 重算时对聊天条目再建一遍（且漏掉本层已按发言人解析的边）；
// 细分类型写在正文「【待办】」前缀里，kg_search 按 kind=chatitem 或来源前缀 chats- 都能单独筛。
const NodeKind = "chatitem"

// SourceName 是某天聊天条目在图里的来源名，重跑同一天整体替换。
func SourceName(date string) string { return "chats-" + date }

// RepoIndex 把聊天里写的仓名（people.yaml 的 id、owner/name、name）解析到仓；同一写法对到两个仓时视为不明。
type RepoIndex struct {
	m   map[string]people.Repo
	amb map[string]bool
}

// NewRepoIndex 用 people.yaml 的 repos 建索引。
func NewRepoIndex(rs []people.Repo) RepoIndex {
	ix := RepoIndex{m: map[string]people.Repo{}, amb: map[string]bool{}}
	put := func(k string, r people.Repo) {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" {
			return
		}
		if prev, ok := ix.m[k]; ok && prev.ID != r.ID {
			ix.amb[k] = true
		}
		ix.m[k] = r
	}
	for _, r := range rs {
		put(r.ID, r)
		if r.GitHub != "" {
			put(r.GitHub, r)
			put(path.Base(r.GitHub), r)
		}
	}
	return ix
}

// Lookup 精确解析一个写法（不分大小写，允许带 github.com/ 前缀）。
func (ix RepoIndex) Lookup(s string) (people.Repo, bool) {
	k := strings.ToLower(strings.TrimSpace(s))
	k = strings.TrimPrefix(strings.TrimPrefix(k, "https://"), "github.com/")
	if ix.amb[k] {
		return people.Repo{}, false
	}
	r, ok := ix.m[k]
	return r, ok
}

// Mentioned 返回正文里出现的仓（按 ≥5 字符的写法子串匹配，避免短 id 误命中）。
func (ix RepoIndex) Mentioned(text string) map[string]people.Repo {
	low := strings.ToLower(text)
	out := map[string]people.Repo{}
	for k, r := range ix.m {
		if !ix.amb[k] && len(k) >= 5 && strings.Contains(low, k) {
			out[r.ID] = r
		}
	}
	return out
}

// Resolver 把抽取条目解析成带链接、人、仓、PR 的条目。
type Resolver struct {
	Match   people.Matcher
	Me      string   // 本人 person id；不给本人建「被提到」边
	MeNames []string // 本人的姓名与别名（日报里「相关人」去掉本人）
	Repos   RepoIndex
}

// NewResolver 从 people.yaml 建解析器。
func NewResolver(f *people.File) Resolver {
	r := Resolver{Match: people.NewMatcher(f), Me: f.Me, Repos: NewRepoIndex(f.Repos)}
	for _, p := range f.People {
		if p.ID == f.Me {
			r.MeNames = append(append([]string{p.ID, p.Name}, p.Aliases...), p.GitHub...)
		}
	}
	return r
}

// MeDescription 是提示词里「我」的说明。
func MeDescription(f *people.File) string {
	for _, p := range f.People {
		if p.ID == f.Me {
			if len(p.Aliases) > 0 {
				return p.Name + "（别名：" + strings.Join(p.Aliases, "、") + "）"
			}
			return p.Name
		}
	}
	return "本人"
}

// PRStatus 是一处 PR 引用及其查询结果。
type PRStatus struct {
	Repo  string // owner/name；空 = 只写了 #N 且定位不到仓
	Num   int
	State string
	Title string
	Err   string
}

// Entry 是解析后的条目。
type Entry struct {
	Item
	Conv      *Conv
	Seq       int
	Link      string
	Time      string
	PersonIDs []string
	RepoIDs   []string
	PRs       []PRStatus
	Others    []string // 除本人外的人名原文（日报与节点正文展示）
	Mine      bool     // 等我回复，或我的待办
	Work      string   // 日报「关联工作」，由 Runner 填
}

// isMe 判断一个人名是不是本人。
func (r Resolver) isMe(name string) bool {
	name = strings.TrimSpace(name)
	return name == "我" || (r.Me != "" && r.Match.Match(name) == r.Me)
}

// Resolve 给一个会话的条目补上原消息链接 / 时间、相关人 id（含依据消息的发言人）、仓、PR。
// 只写 #N 的 PR：会话里（条目 refs 或精简稿正文）只出现一个仓时归到它，否则不猜。
func (r Resolver) Resolve(c *Conv, items []Item) []Entry {
	def := r.convRepo(c, items)
	var out []Entry
	for i, it := range items {
		e := Entry{Item: it, Conv: c, Seq: i, Time: c.Date}
		names := append(append([]string{}, it.People...), it.Owner)
		if it.Msg >= 1 && it.Msg <= len(c.Msgs) {
			m := c.Msgs[it.Msg-1]
			e.Link, e.Time = m.Link, m.Time.Format("2006-01-02 15:04")
			if m.SenderType == "user" {
				names = append(names, m.Sender)
			}
		} else if c.File != "" {
			e.Link = c.File
		}
		seen := map[string]bool{}
		for _, n := range names {
			id := r.Match.Match(strings.TrimSpace(n))
			if id == "" || id == r.Me || seen[id] {
				continue
			}
			seen[id] = true
			e.PersonIDs = append(e.PersonIDs, id)
		}
		e.Others = r.otherPeople(it.People)
		e.Mine = it.Kind == "waiting" || (it.Kind == "todo" && r.isMe(it.Owner))
		rs := map[string]bool{}
		addRepo := func(id string) {
			if !rs[id] {
				rs[id] = true
				e.RepoIDs = append(e.RepoIDs, id)
			}
		}
		for _, ref := range it.Refs {
			if repo, ok := r.Repos.Lookup(ref); ok {
				addRepo(repo.ID)
			}
		}
		seenPR := map[string]bool{} // 同一个 PR 写法不同（仓名#N / owner/仓名#N / 链接）只查一次
		for _, p := range ParsePRRefs(append(append([]string{}, it.Refs...), it.Text)...) {
			st := PRStatus{Num: p.Num}
			if p.Repo != "" {
				repo, ok := r.Repos.Lookup(p.Repo)
				if !ok {
					continue // 写了仓名但不是 people.yaml 里的仓（如 issue#3），不查
				}
				st.Repo = repo.GitHub
				addRepo(repo.ID)
			} else if def.ID != "" {
				st.Repo = def.GitHub
			}
			if k := fmt.Sprintf("%s#%d", st.Repo, st.Num); !seenPR[k] {
				seenPR[k] = true
				e.PRs = append(e.PRs, st)
			}
		}
		out = append(out, e)
	}
	return out
}

// convRepo 是会话里唯一出现的仓（条目 refs + 精简稿正文）；0 个或多个返回空。
func (r Resolver) convRepo(c *Conv, items []Item) people.Repo {
	found := r.Repos.Mentioned(Transcript(c))
	for _, it := range items {
		for _, ref := range it.Refs {
			if repo, ok := r.Repos.Lookup(ref); ok {
				found[repo.ID] = repo
			}
			for _, p := range ParsePRRefs(ref) {
				if repo, ok := r.Repos.Lookup(p.Repo); p.Repo != "" && ok {
					found[repo.ID] = repo
				}
			}
		}
	}
	if len(found) != 1 {
		return people.Repo{}
	}
	for _, repo := range found {
		if repo.GitHub != "" {
			return repo
		}
	}
	return people.Repo{}
}

// otherPeople 是条目里除本人外的人名原文。
func (r Resolver) otherPeople(names []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || seen[n] || r.isMe(n) {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// NodeText 是图里一条聊天条目的正文：条目 + 会话名 + 日期 + 人 + 关联 + 链接（不含聊天原文）。
func NodeText(e Entry) string {
	parts := []string{"【" + KindLabel[e.Kind] + "】" + e.Text}
	if e.Kind == "todo" && e.Owner != "" {
		parts[0] += "（谁做：" + e.Owner + "）"
	}
	parts = append(parts, "会话："+e.Conv.Name+"（"+e.Conv.Kind+"）", "时间："+e.Time)
	if len(e.Others) > 0 {
		parts = append(parts, "相关人："+strings.Join(e.Others, "、"))
	}
	if len(e.Refs) > 0 {
		parts = append(parts, "关联："+strings.Join(e.Refs, "、"))
	}
	if e.Link != "" {
		parts = append(parts, "链接："+e.Link)
	}
	return strings.Join(parts, "｜")
}

// Build 把一天的条目转成节点与边（来源 chats-<日期>）。
func Build(date string, entries []Entry) ([]store.Node, []store.Edge) {
	var nodes []store.Node
	var edges []store.Edge
	for _, e := range entries {
		id := fmt.Sprintf("chat:%s:%s:%d", date, Hash8(e.Conv.Key), e.Seq)
		nodes = append(nodes, store.Node{
			ID: id, Kind: NodeKind, Name: e.Conv.Name, Repo: SourceName(date), File: e.Link,
			Text: NodeText(e),
		})
		ev := SourceName(date) + " " + e.Conv.Name
		for _, pid := range e.PersonIDs {
			edges = append(edges, store.Edge{Src: id, Dst: people.PPerson + pid, Kind: "MENTIONS", Evidence: ev})
		}
		for _, rid := range e.RepoIDs {
			edges = append(edges, store.Edge{Src: id, Dst: people.PRepo + rid, Kind: "MENTIONS", Evidence: ev})
		}
	}
	return nodes, edges
}
