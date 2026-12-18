package today

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ---------- 事项 ----------
//
// 清单里的一行是「候选」，每天重新汇总；「事项」是跨天的一件事：编号（it-0001）不变，记首次出现日期、状态与状态历史，
// 挂着它在各来源（聊天 / PR / 台账 / 会话 / 记忆）留下的痕迹。真值在 items.json，每天跑完整体写进图（来源 items）。
//
// 候选 → 事项的匹配顺序：强键（同一条痕迹 / 同一组 PR）→ 模型（一次调用，只认真实 id）→ 文本相似兜底。
// 关闭：每条痕迹都了结才关（PR 合并 / 关闭，台账行标完成 / 被取代 / 消失，聊天后续已处理，记忆不再在途，并入别件；见 TraceDone）。不设沉寂：没关的一直留着。

// 事项状态。
const (
	StNew      = "新来的"
	StWaitMe   = "等我"
	StWaitElse = "等别人"
	StDoing    = "在做"
	StDone     = "已完成"
)

// 相似度阈值：台账同一行（措辞小改、行号漂移）要高；聊天沿用 DedupeChat 的 dupThreshold。
const ledgerSameLine = 0.8

// Book 是 items.json 的内容。
type Book struct {
	Version int     `json:"version"`
	Next    int     `json:"next"`               // 下一个编号；只增不回收
	LastRun string  `json:"last_run,omitempty"` // 最近一次写盘的清单日期；早于它的日期只算不写
	Items   []*Item `json:"items"`
}

// Item 是一件跨天的事。
type Item struct {
	ID          string            `json:"id"`
	Title       string            `json:"title"`
	Who         []string          `json:"who"`
	Opened      string            `json:"opened"`    // 首次出现日期（各痕迹最早的来源日期，不晚于首次跟踪那天）
	LastSeen    string            `json:"last_seen"` // 最近一次有候选挂上来的日期
	Status      string            `json:"status"`
	ClosedOn    string            `json:"closed_on,omitempty"`
	CloseReason string            `json:"close_reason,omitempty"`
	History     []StatusChange    `json:"history"`
	PRs         []string          `json:"prs,omitempty"`       // 关联 PR（owner/repo#N 小写；短写认不出仓的原样）
	PRStates    map[string]string `json:"pr_states,omitempty"` // 最近一次查到的 PR 状态
	Traces      []*Trace          `json:"traces"`
}

// StatusChange 是一次状态切换。
type StatusChange struct {
	Date   string `json:"date"`
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason"`
}

// Trace 是事项在某个来源里的一条痕迹；身份字段按来源不同各用几个（见 SameTrace）。
type Trace struct {
	Source   string   `json:"source"`
	Kind     string   `json:"kind"`
	Title    string   `json:"title"`
	Who      []string `json:"who,omitempty"`
	Where    string   `json:"where,omitempty"`
	Links    []Link   `json:"links,omitempty"`
	First    string   `json:"first"` // 首次挂上的日期
	Last     string   `json:"last"`  // 最近一次见到的日期
	Since    string   `json:"since,omitempty"`
	Waiting  bool     `json:"waiting,omitempty"`
	Decision bool     `json:"decision,omitempty"`
	PRs      []string `json:"prs,omitempty"`
	PR       string   `json:"pr,omitempty"`      // PR 看板：owner/repo#N
	NodeID   string   `json:"node_id,omitempty"` // 聊天 / 会话：图节点 id
	MsgKey   string   `json:"msg_key,omitempty"` // 聊天：msg:openChatId:position（辅助，不单独作数）
	ConvHash string   `json:"conv_hash,omitempty"`
	File     string   `json:"file,omitempty"` // 台账 / 会话 / 记忆
	Line     int      `json:"line,omitempty"`
	Text     string   `json:"text,omitempty"` // 台账：整行快照（判同一行、判取代用）
	FollowUp string   `json:"follow_up,omitempty"`
	Done     string   `json:"done,omitempty"` // 这条痕迹了结的原因；空 = 还开着
	DoneOn   string   `json:"done_on,omitempty"`
}

// ---------- 存取 ----------

// LoadBook 读 items.json：文件不存在 = 空账本；存在但解析不了返回错误（调用方不得覆盖它）。
func LoadBook(path string) (*Book, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &Book{Version: 1, Next: 1}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读 %s: %w", path, err)
	}
	var bk Book
	if err := json.Unmarshal(b, &bk); err != nil {
		return nil, fmt.Errorf("items.json 损坏（%s），不覆盖，请人工检查: %w", path, err)
	}
	if bk.Version == 0 {
		bk.Version = 1
	}
	if bk.Next < 1 {
		bk.Next = 1
	}
	// 编号不变式：id 唯一，且 Next 大于已有最大编号（next 缺失 / 被手改小时不发重复编号）
	seen := map[string]bool{}
	for _, it := range bk.Items {
		if it == nil {
			return nil, fmt.Errorf("items.json 损坏（%s）：有空事项，不覆盖", path)
		}
		if seen[it.ID] {
			return nil, fmt.Errorf("items.json 损坏（%s）：事项编号 %s 重复，不覆盖", path, it.ID)
		}
		seen[it.ID] = true
		if n, ok := itemNum(it.ID); ok && n >= bk.Next {
			bk.Next = n + 1
		}
	}
	return &bk, nil
}

var reItemID = regexp.MustCompile(`^(?:item:)?it-(\d+)$`)

// itemNum 取事项编号的数字部分（it-0012 → 12）。
func itemNum(id string) (int, bool) {
	m := reItemID.FindStringSubmatch(strings.ToLower(strings.TrimSpace(id)))
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

// SaveBook 原子写：先写同目录临时文件再 rename，写到一半断电不会留下半截文件。
func SaveBook(path string, bk *Book) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(bk, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".items-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // rename 成功后这里是空操作
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ---------- 天数 ----------

// DaysOpen 是事项已挂的自然日数：opened 与 today 都是 Asia/Shanghai 的日期（YYYY-MM-DD），同一天为 0；格式不对返回 0。
func DaysOpen(opened, today string) int {
	d := DaysBetween(opened, today)
	if d < 0 {
		return 0
	}
	return d
}

// ---------- 痕迹身份 ----------

// TraceOf 把一条（合并前的）候选转成痕迹。
func TraceOf(c Candidate, r *RepoResolver, today string) *Trace {
	t := &Trace{Source: c.Source, Kind: c.Kind, Title: c.Title, Who: append([]string(nil), c.Who...), Where: c.Where,
		Links: append([]Link(nil), c.Links...), First: today, Last: today, Since: c.Since, Waiting: c.Waiting, Decision: c.Decision,
		NodeID: c.NodeID, ConvHash: c.ConvHash, File: c.File, Line: c.Line, Text: c.Text, FollowUp: c.FollowUp}
	t.PRs = CandPRs(c, r)
	if c.Source == SrcPR && len(t.PRs) > 0 {
		t.PR = t.PRs[0]
	}
	if c.Source == SrcChat {
		for _, l := range c.Links {
			if k := ChatRef(l.URL); k != "" {
				t.MsgKey = k
				break
			}
		}
	}
	if c.Source == SrcLedger && t.Text == "" {
		t.Text = c.Title
	}
	return t
}

// CandPRs 是候选提到的 PR（owner/repo#N，去掉 pr: 前缀，排序）。
func CandPRs(c Candidate, r *RepoResolver) []string {
	var out []string
	for _, k := range IdentityKeys(c, r) {
		if strings.HasPrefix(k, "pr:") {
			out = append(out, strings.TrimPrefix(k, "pr:"))
		}
	}
	sort.Strings(out)
	return dedupe(out)
}

// SameTrace 判两条痕迹是不是同一条（跨天再见到）：
//   - PR 看板：同一个 PR
//   - 台账：同一份文件，整行相同或相似度 ≥ ledgerSameLine（措辞小改、行号漂移都认）
//   - 聊天：同一节点；或（同一条飞书消息 或 同一会话）且同类型且正文相似 ≥ dupThreshold。
//     飞书 position 同会话×日多条共用，单靠它不算
//   - 会话：同一文件同一行（或同一节点）；记忆：同一文件
func SameTrace(a, b *Trace) bool {
	if a.Source != b.Source {
		return false
	}
	switch a.Source {
	case SrcPR:
		return a.PR != "" && a.PR == b.PR
	case SrcLedger:
		return a.File != "" && a.File == b.File && (a.Text == b.Text || Similarity(a.Text, b.Text) >= ledgerSameLine)
	case SrcChat:
		if a.NodeID != "" && a.NodeID == b.NodeID {
			return true
		}
		sameConv := (a.MsgKey != "" && a.MsgKey == b.MsgKey) || (a.ConvHash != "" && a.ConvHash == b.ConvHash)
		return sameConv && a.Kind == b.Kind && (a.Title == b.Title || Similarity(a.Title, b.Title) >= dupThreshold)
	case SrcSession:
		return (a.NodeID != "" && a.NodeID == b.NodeID) || (a.File != "" && a.File == b.File && a.Line == b.Line)
	case SrcMemory:
		return a.File != "" && a.File == b.File
	}
	return false
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x := append([]string(nil), a...)
	y := append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

// prCompatible：候选与事项都带 PR 时，两组 PR 必须完全相同才许挂（不桥接：提到 A、B 两个 PR 的不挂到只对应 A 的事项，同 MergeCandidates）。
// 没 PR 的可以挂到带 PR 的事项上：事项按「每条痕迹都了结」才关（见 ItemCloseReason），PR 合并只了结 PR 痕迹，挂进来的聊天 / 待定点不会被连带关掉。
func prCompatible(cand, item []string) bool {
	return len(cand) == 0 || len(item) == 0 || sameSet(cand, item)
}

// ---------- 匹配 ----------

// matchNode 是匹配阶段的一个事项：已有的（item 非空），或本次新建的（temp 编号 new1…）。
type matchNode struct {
	item   *Item
	temp   string
	title  string
	who    []string
	prs    []string
	traces []*Trace
	cands  []string // 挂上来的候选 Key（新建的用）
}

func (n *matchNode) id() string {
	if n.item != nil {
		return n.item.ID
	}
	return n.temp
}

// MatchStats 是匹配统计（进数据源状态）。
type MatchStats struct {
	Strong, Model, Text, New int
	Merged                   int // 同一条痕迹已挂在别件事项上、在那边标「并入」了结的条数
	ModelNote                string
}

// matchCand 是一条（合并后的）候选的匹配输入。
type matchCand struct {
	c      Candidate
	traces []*Trace
	prs    []string
}

// mergedPrefix 是「同一条痕迹已挂在编号更小的事项上」时，其余事项里这条痕迹的了结原因前缀。
const mergedPrefix = "并入 "

func mergedAway(t *Trace) bool { return strings.HasPrefix(t.Done, mergedPrefix) }

// strongHits 按强键找事项，收集全部命中：任一痕迹与事项已有痕迹是同一条（已标「并入」的不算）；
// 没有痕迹命中时，候选的 PR 组与事项的 PR 组完全相同且唯一也算。
func strongHits(mc matchCand, pool []*matchNode) []*matchNode {
	var hits []*matchNode
	hit := map[*matchNode]bool{}
	for _, n := range pool {
		for _, t := range mc.traces {
			for _, o := range n.traces {
				if !mergedAway(o) && SameTrace(t, o) && !hit[n] {
					hit[n] = true
					hits = append(hits, n)
				}
			}
		}
	}
	if len(hits) > 0 || len(mc.prs) == 0 {
		return hits
	}
	var one *matchNode
	for _, n := range pool {
		if len(n.prs) > 0 && sameSet(n.prs, mc.prs) {
			if one != nil {
				return nil // 不唯一不猜
			}
			one = n
		}
	}
	if one == nil {
		return nil
	}
	return []*matchNode{one}
}

// strongWinner：命中多件时挂到编号最小的已有事项；全是本次新建的取最先出现的。
func strongWinner(hits []*matchNode) *matchNode {
	var win *matchNode
	for _, n := range hits {
		switch {
		case win == nil:
			win = n
		case n.item != nil && (win.item == nil || idLess(n.item.ID, win.item.ID)):
			win = n
		}
	}
	return win
}

// idLess 按编号数字比大小（it-9999 < it-10000）；认不出编号的按字符串。
func idLess(a, b string) bool {
	x, okA := itemNum(a)
	y, okB := itemNum(b)
	if okA && okB {
		return x < y
	}
	return a < b
}

// markMerged 把事项 n 里与候选痕迹是同一条的开着的痕迹标「并入 <winID>」了结（一条痕迹只挂在一件事项上）。返回标了几条。
func markMerged(n *matchNode, ts []*Trace, winID, today string) int {
	marked := 0
	for _, o := range n.item.Traces {
		if o.Done != "" {
			continue
		}
		for _, t := range ts {
			if SameTrace(t, o) {
				o.Done, o.DoneOn = mergedPrefix+winID, today
				marked++
				break
			}
		}
	}
	return marked
}

// uf 是新建事项之间、新建与已有之间的合并（模型 / 文本阶段把两条新候选判成同一件事时用）。
type uf map[*matchNode]*matchNode

func (u uf) find(n *matchNode) *matchNode {
	for u[n] != nil && u[n] != n {
		n = u[n]
	}
	return n
}

// union 把 a 并进 b；两边都是已有事项时拒绝（不合并两件已有的事）。
// 不变式：任一事项的 PR 组只来自一组相容的 PR。配对是逐条校验的，链式（c1→c2→事项）与扇入（c1、c2→同一事项）
// 会让两组不同的 PR 经第三方汇到一起，所以合并前用两边当前的根（已累积的 PR 组）重判 prCompatible，不过就丢这对。
func (u uf) union(a, b *matchNode) bool {
	ra, rb := u.find(a), u.find(b)
	if ra == rb {
		return false
	}
	if ra.item != nil && rb.item != nil {
		return false
	}
	if !prCompatible(ra.prs, rb.prs) {
		return false
	}
	if ra.item != nil { // 已有事项做根
		ra, rb = rb, ra
	}
	u[ra] = rb
	rb.traces = append(rb.traces, ra.traces...)
	rb.cands = append(rb.cands, ra.cands...)
	rb.who = unionStr(rb.who, ra.who)
	rb.prs = dedupe(append(rb.prs, ra.prs...))
	sort.Strings(rb.prs)
	return true
}

// AssignResult 是匹配结果：每条候选（Key）挂到哪个事项；新建事项已编号并加进 Book。
type AssignResult struct {
	ItemOf  map[string]*Item
	Created []*Item
	Stats   MatchStats
	book    *Book // ApplyAssign 查「这条痕迹是否已挂在别件事项上」用
}

// PairFinder 是模型 / 文本兜底的统一形状：给未关闭事项与新候选，返回 (候选 Key → 事项 id 或另一条新候选 Key) 的配对。
type PairFinder func(in MatchInput) ([]MatchPair, error)

// AssignItems 把今天的候选挂到事项上（不改状态；强键命中多件时会把其余件里的同一痕迹标「并入」）。顺序：强键 → finder（模型，失败退文本相似）。
// 新候选 = 强键没挂上的；finder 只能把它挂到未关闭事项或另一条新候选上，配对经 ValidatePairs 校验。
func AssignItems(bk *Book, cands []Candidate, r *RepoResolver, today string, model PairFinder) AssignResult {
	res := AssignResult{ItemOf: map[string]*Item{}, book: bk}
	var pool []*matchNode
	for _, it := range bk.Items {
		pool = append(pool, &matchNode{item: it, title: it.Title, who: it.Who, prs: append([]string(nil), it.PRs...),
			traces: append([]*Trace(nil), it.Traces...)})
	}
	u := uf{}
	nodeOf := map[string]*matchNode{}
	var fresh []*matchNode // 本次新建（按出现顺序）
	mcs := make([]matchCand, len(cands))
	for i, c := range cands {
		mc := matchCand{c: c}
		for _, p := range c.PartsOrSelf() {
			mc.traces = append(mc.traces, TraceOf(p, r, today))
		}
		mc.prs = CandPRs(c, r)
		mcs[i] = mc
		if hits := strongHits(mc, pool); len(hits) > 0 {
			// 不变式：一条痕迹只挂在一件事项上。命中多件 → 挂到编号最小的一件，其余已有事项里的同一痕迹标「并入」了结
			// （其余件因此全部了结的，在 Track 里按 ItemCloseReason 关闭）；命中的其余新建节点并过来。
			n := strongWinner(hits)
			if n.item == nil {
				n = u.find(n)
			}
			for _, h := range hits {
				switch {
				case h == n:
				case h.item != nil:
					res.Stats.Merged += markMerged(h, mc.traces, n.item.ID, today)
				default:
					u.union(h, n)
				}
			}
			nodeOf[c.Key] = n
			if n.item == nil {
				n.traces = append(n.traces, mc.traces...)
				n.cands = append(n.cands, c.Key)
				n.who = unionStr(n.who, c.Who)
				n.prs = dedupe(append(append([]string(nil), n.prs...), mc.prs...))
				sort.Strings(n.prs)
			}
			res.Stats.Strong++
			continue
		}
		n := &matchNode{temp: fmt.Sprintf("new%d", len(fresh)+1), title: c.Title, who: append([]string(nil), c.Who...),
			prs: mc.prs, traces: append([]*Trace(nil), mc.traces...), cands: []string{c.Key}}
		fresh = append(fresh, n)
		pool = append(pool, n)
		nodeOf[c.Key] = n
	}

	// 新候选：自己单独新建、还没别的候选挂上来的
	in := MatchInput{Today: today}
	candNode := map[string]*matchNode{}
	targets := map[string]*matchNode{}
	for _, n := range pool {
		if n.item != nil && n.item.Status == StDone {
			continue // 已完成的只靠强键重新打开，不给模型
		}
		if u.find(n) != n {
			continue // 强键阶段已并进别的节点
		}
		if n.item == nil && len(n.cands) == 1 {
			c := cands[indexOfKey(cands, n.cands[0])]
			in.Cands = append(in.Cands, MatchCand{Key: c.Key, Title: traceDesc(n.traces, c.Title), Who: c.Who, PRs: n.prs})
			candNode[c.Key] = n
			continue
		}
		in.Items = append(in.Items, MatchItem{ID: n.id(), Title: traceDesc(n.traces, n.title), Who: n.who, PRs: n.prs})
		targets[n.id()] = n
	}
	if len(in.Cands) > 0 && (len(in.Items) > 0 || len(in.Cands) > 1) {
		pairs, how := findPairs(in, model, &res.Stats)
		for _, p := range ValidatePairs(pairs, in) {
			a := candNode[p.Cand]
			b := targets[p.Item]
			if b == nil {
				b = candNode[p.Item]
			}
			if a == nil || b == nil || !u.union(a, b) {
				continue
			}
			if how == "model" {
				res.Stats.Model++
			} else {
				res.Stats.Text++
			}
		}
	}

	// 落地：新建的按出现顺序编号；挂到已有事项的把痕迹留给 ApplyAssign 去 upsert
	for _, c := range cands {
		n := u.find(nodeOf[c.Key])
		if n.item == nil {
			n.item = &Item{ID: fmt.Sprintf("it-%04d", bk.Next), Title: n.title, Status: ""}
			bk.Next++
			bk.Items = append(bk.Items, n.item)
			res.Created = append(res.Created, n.item)
		}
		res.ItemOf[c.Key] = n.item
	}
	res.Stats.New = len(res.Created)
	return res
}

// traceDesc 是给模型 / 文本兜底看的描述：各痕迹的整行原文（台账行不截断到 120 字，后半句常写着另一个待定点），去重后拼起来。
func traceDesc(ts []*Trace, fallback string) string {
	var parts []string
	for _, t := range ts {
		s := t.Text
		if s == "" {
			s = t.Title
		}
		parts = append(parts, s)
	}
	parts = dedupe(parts)
	if len(parts) == 0 {
		return fallback
	}
	if len(parts) > 3 {
		parts = parts[len(parts)-3:] // 最近挂上的三条
	}
	return Trunc(strings.Join(parts, " ／ "), 300)
}

func indexOfKey(cs []Candidate, key string) int {
	for i, c := range cs {
		if c.Key == key {
			return i
		}
	}
	return -1
}

// findPairs 先问模型，失败或没配置退文本相似。how = model / text。
func findPairs(in MatchInput, model PairFinder, st *MatchStats) ([]MatchPair, string) {
	if model != nil {
		pairs, err := model(in)
		if err == nil {
			st.ModelNote = fmt.Sprintf("模型判 %d 对", len(pairs))
			return pairs, "model"
		}
		st.ModelNote = "模型失败，退回文本相似：" + Trunc(err.Error(), 80)
	} else {
		st.ModelNote = "未调模型，用文本相似"
	}
	return TextPairs(in), "text"
}

// MatchInput 是给模型 / 文本兜底的输入：未关闭事项（含本次已由强键合成的新事项）与新候选。
type MatchInput struct {
	Today string
	Items []MatchItem
	Cands []MatchCand
}

// MatchItem 是一个未关闭事项。
type MatchItem struct {
	ID    string
	Title string
	Who   []string
	PRs   []string
}

// MatchCand 是一条新候选。
type MatchCand struct {
	Key   string
	Title string
	Who   []string
	PRs   []string
}

// MatchPair 是一对「候选 → 事项 id（或另一条新候选 Key）」。
type MatchPair struct {
	Cand string `json:"cand"`
	Item string `json:"item"`
}

// ValidatePairs 只留：候选是真实的新候选、目标是真实的事项 id 或另一条新候选、不指向自己、PR 组相容（不桥接）、
// 每条候选只认第一对。模型编造的 id 一律丢掉，宁缺不错。
func ValidatePairs(pairs []MatchPair, in MatchInput) []MatchPair {
	cand := map[string]MatchCand{}
	for _, c := range in.Cands {
		cand[c.Key] = c
	}
	item := map[string]MatchItem{}
	for _, it := range in.Items {
		item[it.ID] = it
	}
	seen := map[string]bool{}
	var out []MatchPair
	for _, p := range pairs {
		p.Cand, p.Item = strings.TrimSpace(p.Cand), strings.TrimSpace(p.Item)
		c, ok := cand[p.Cand]
		if !ok || seen[p.Cand] || p.Item == p.Cand {
			continue
		}
		var prs []string
		if it, ok := item[p.Item]; ok {
			prs = it.PRs
		} else if o, ok := cand[p.Item]; ok {
			prs = o.PRs
		} else {
			continue
		}
		if !prCompatible(c.PRs, prs) {
			continue
		}
		seen[p.Cand] = true
		out = append(out, p)
	}
	return out
}

// TextPairs 是文本兜底：每条新候选找相似度 ≥ dupThreshold 的事项（或排在它前面的新候选），同人优先、再取最相似。
func TextPairs(in MatchInput) []MatchPair {
	type target struct {
		id    string
		title string
		who   []string
		prs   []string
	}
	var ts []target
	for _, it := range in.Items {
		ts = append(ts, target{it.ID, it.Title, it.Who, it.PRs})
	}
	var out []MatchPair
	for _, c := range in.Cands {
		best, bestSim, bestSame := "", 0.0, false
		for _, t := range ts {
			if !prCompatible(c.PRs, t.prs) {
				continue
			}
			sim := Similarity(c.Title, t.title)
			if sim < dupThreshold {
				continue
			}
			same := len(c.Who) > 0 && len(intersect(c.Who, t.who)) > 0
			if best == "" || (same && !bestSame) || (same == bestSame && sim > bestSim) {
				best, bestSim, bestSame = t.id, sim, same
			}
		}
		if best != "" {
			out = append(out, MatchPair{Cand: c.Key, Item: best})
		}
		ts = append(ts, target{c.Key, c.Title, c.Who, c.PRs}) // 后面的新候选可以挂到它上
	}
	return out
}

// ---------- 挂接 ----------

// ApplyAssign 把候选的痕迹 upsert 进事项。返回本次有「新动静」的已有事项（加了以前没有的痕迹）、本次见到的事项，
// 与因「已挂在别件事项上」而没追加的痕迹条数（一条痕迹只挂在一件事项上；别件里标了「并入」的不算挂着）。
func ApplyAssign(res AssignResult, cands []Candidate, r *RepoResolver, today string) (newActivity map[*Item]string, seen map[*Item]bool, skipped int) {
	newActivity = map[*Item]string{}
	seen = map[*Item]bool{}
	heldElsewhere := func(it *Item, t *Trace) bool {
		if res.book == nil {
			return false
		}
		for _, other := range res.book.Items {
			if other == it {
				continue
			}
			for _, o := range other.Traces {
				if !mergedAway(o) && SameTrace(t, o) {
					return true
				}
			}
		}
		return false
	}
	created := map[*Item]bool{}
	for _, it := range res.Created {
		created[it] = true
	}
	for _, c := range cands {
		it := res.ItemOf[c.Key]
		if it == nil {
			continue
		}
		seen[it] = true
		it.LastSeen = today
		it.Who = unionStr(it.Who, c.Who)
		for _, p := range c.PartsOrSelf() {
			t := TraceOf(p, r, today)
			var old *Trace
			for _, o := range it.Traces {
				if SameTrace(t, o) {
					old = o
					break
				}
			}
			if old == nil {
				if heldElsewhere(it, t) {
					skipped++
					continue
				}
				it.Traces = append(it.Traces, t)
				if !created[it] {
					if _, ok := newActivity[it]; !ok {
						newActivity[it] = Trunc(p.Source+"："+p.Title, 60)
					}
				}
				it.PRs = dedupe(append(it.PRs, t.PRs...))
				sort.Strings(it.PRs)
				continue
			}
			// 再次见到：刷新可变部分（标题措辞、行号、链接、后续），了结状态不动
			old.Last, old.Title, old.Links, old.Who = today, t.Title, t.Links, unionStr(old.Who, t.Who)
			old.Kind, old.Waiting, old.Decision = t.Kind, t.Waiting, t.Decision
			if t.Line > 0 {
				old.Line = t.Line
			}
			if t.Text != "" {
				old.Text = t.Text
			}
			if t.NodeID != "" {
				old.NodeID = t.NodeID
			}
			if t.FollowUp != "" {
				old.FollowUp = t.FollowUp
			}
		}
		if created[it] {
			opened := today
			for _, t := range it.Traces {
				if t.Since != "" && t.Since < opened && DaysBetween(t.Since, today) >= 0 {
					opened = t.Since
				}
			}
			if it.Opened == "" || opened < it.Opened {
				it.Opened = opened
			}
		}
	}
	return newActivity, seen, skipped
}

// ---------- 关闭 ----------

// PR 状态（gh pr view 的 state）。
const (
	PRMerged = "MERGED"
	PRClosed = "CLOSED"
	PROpen   = "OPEN"
)

// PRCloseReason：这组 PR 全部 MERGED / CLOSED 时返回原因；有 PR 状态未知（查失败、仓名认不出）或还开着返回空。
func PRCloseReason(prs []string, states map[string]string) string {
	if len(prs) == 0 {
		return ""
	}
	var parts []string
	for _, p := range prs {
		s := states[p]
		if s != PRMerged && s != PRClosed {
			return ""
		}
		word := "已合并"
		if s == PRClosed {
			word = "已关闭"
		}
		parts = append(parts, shortPR(p)+" "+word)
	}
	return "PR 全部合并 / 关闭：" + strings.Join(parts, "、")
}

func shortPR(p string) string {
	repo, num, ok := strings.Cut(p, "#")
	if !ok {
		return p
	}
	return shortRepo(repo) + "#" + num
}

// reSupersede：后文里表示「这件事已经了结」的词（取代判定用；与 reDoneMark 一起用）。
var reSupersede = regexp.MustCompile(`均合|已合|合入|合进|已合并|已完成|已上线|已部署|已解决|已处理|✅|作废|取消|不再需要`)

// normLedgerLine 与 ParseLedger 取正文同口径。
func normLedgerLine(l string) string {
	return strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "-*·> "))
}

// LedgerTraceDone 判一行台账快照现在是否已了结（content 是台账当前全文）：
//  1. 找回这一行：整行相同或相似度 ≥ ledgerSameLine，多处命中取离原行号最近的；找不到 = 行已从文件消失
//  2. 找到的行带完成标记（reDoneMark：✅ / 已完成 / 已合 / 删除线…）
//  3. 被后文同话题行取代：它之后的某行与它共享一个 PR，或相似度 ≥ followThreshold，且写了了结词（reSupersede，如「均合」）
func LedgerTraceDone(t *Trace, content string, r *RepoResolver) (bool, string) {
	lines := strings.Split(content, "\n")
	at, bestDist := -1, 0
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		n := normLedgerLine(l)
		if n == "" || (n != t.Text && Similarity(n, t.Text) < ledgerSameLine) {
			continue
		}
		d := i + 1 - t.Line
		if d < 0 {
			d = -d
		}
		if at < 0 || d < bestDist {
			at, bestDist = i, d
		}
	}
	if at < 0 {
		return true, fmt.Sprintf("台账行已从文件消失（原 :%d）", t.Line)
	}
	if reDoneMark.MatchString(lines[at]) {
		return true, fmt.Sprintf("台账 :%d 已标完成", at+1)
	}
	ctx := t.Where + " " + t.File
	for j := at + 1; j < len(lines); j++ {
		l := strings.TrimSpace(lines[j])
		if l == "" || strings.HasPrefix(l, "#") || !(reSupersede.MatchString(l) || reDoneMark.MatchString(l)) {
			continue
		}
		related := len(intersect(t.PRs, PRRefsCtx(l, ctx+" "+l, r))) > 0 || Similarity(normLedgerLine(l), t.Text) >= followThreshold
		if related {
			return true, fmt.Sprintf("被台账 :%d 取代：%s", j+1, Trunc(normLedgerLine(l), 40))
		}
	}
	return false, ""
}

// ---------- 状态 ----------

// StatusInput 是一次状态判定的输入（全部由调用方算好，NextStatus 是纯函数）。
type StatusInput struct {
	Cur         string // 当前状态；新建为空
	IsNew       bool   // 今天新建
	FirstDay    bool   // 今天是它首次出现那天（同一天重跑时「新来的」不变）
	NewActivity string // 已有事项今天挂上了以前没有的痕迹（非空 = 有新动静，内容进历史）
	CloseReason string // 关闭条件成立（非空）
	WaitingMe   bool   // 开着的痕迹里有人在等我 / 等我拍板 / 等我评审
	Doing       bool   // 开着的痕迹里有我自己的待办 / 会话待办 / 我的 PR 要动手
	WaitingElse bool   // 只剩还开着的 PR（等别人评审 / 合并）
}

// NextStatus 是状态切换规则：
//
//	新建 + 已满足关闭 → 已完成；新建 → 新来的；首次出现当天重跑仍是新来的
//	已完成 + 新动静且关闭条件不再成立 → 重新打开（按信号定 等我 / 在做 / 等别人）；已完成 → 不动
//	关闭条件成立 → 已完成
//	其余：等我 > 在做 > 等别人；都没有就保持（新来的 → 在做）
func NextStatus(in StatusInput) (next, reason string) {
	active := func() string {
		switch {
		case in.WaitingMe:
			return StWaitMe
		case in.Doing:
			return StDoing
		case in.WaitingElse:
			return StWaitElse
		}
		if in.Cur == "" || in.Cur == StNew || in.Cur == StDone {
			return StDoing
		}
		return in.Cur
	}
	switch {
	case in.IsNew && in.CloseReason != "":
		return StDone, "首次出现时已了结：" + in.CloseReason
	case in.IsNew:
		return StNew, "首次出现"
	case in.Cur == StNew && in.FirstDay && in.CloseReason == "":
		return StNew, ""
	case in.Cur == StDone && in.NewActivity != "" && in.CloseReason == "":
		return active(), "重新打开：有新动静（" + in.NewActivity + "）"
	case in.Cur == StDone:
		return StDone, ""
	case in.CloseReason != "":
		return StDone, in.CloseReason
	}
	n := active()
	if n == in.Cur {
		return n, ""
	}
	return n, "信号变化"
}

// Signals 从事项开着的痕迹与 PR 状态算 等我 / 在做 / 等别人 三个信号。
func Signals(it *Item) (waitingMe, doing, waitingElse bool) {
	for _, t := range it.Traces {
		if t.Done != "" {
			continue
		}
		switch {
		case t.Waiting || t.Decision || t.Kind == KindPRReview || t.Kind == KindPRFeedback:
			waitingMe = true
		case t.Kind == KindTodo || t.Kind == KindSession || t.Kind == KindPRConflict || t.Kind == KindPRMerge || t.Kind == KindPRError:
			doing = true
		}
		for _, p := range waitPRs(t) {
			if it.PRStates[p] == PROpen {
				waitingElse = true
			}
		}
	}
	return
}

// waitPRs 是一条痕迹在等的 PR（PR 合并 / 关闭能了结它的）：PR 看板条目等它自己；台账行等它提到的 PR。
// 聊天提到 PR 不算在等：聊天只按后续了结。
func waitPRs(t *Trace) []string {
	switch t.Source {
	case SrcPR:
		if t.PR != "" {
			return []string{t.PR}
		}
	case SrcLedger:
		return t.PRs
	}
	return nil
}

// LedgerLookup 读台账当前全文：missing = 文件已不存在；err 非空 = 读不了（不据此了结）。
type LedgerLookup func(file string) (content string, missing bool, err error)

// ChatLookup 取同一会话（convHash）里日期晚于 after 的结论 / 决策条目（不限清单的 3 天窗口）；err 非空 = 查不了（不据此了结）。
type ChatLookup func(convHash, after string) (later []ChatItem, err error)

// MemoryLookup 判记忆文件是否还在今天的「在途」里：known = 本次记忆源读成功（读失败不据此了结）。
type MemoryLookup func(file string) (inFlight, known bool)

// TraceLookups 是判痕迹了结要查的外部现状；哪个为 nil 就不按那个来源的信号了结。
type TraceLookups struct {
	Ledger LedgerLookup
	Chat   ChatLookup
	Memory MemoryLookup
}

// TraceDone 判一条开着的痕迹现在是否了结，返回原因（空 = 还开着）。不变式：事项关闭 ⇔ 每条痕迹都已了结。
//
//	PR 看板：这个 PR 已合并 / 关闭
//	台账行：标完成 / 被后文取代 / 行或文件消失（LedgerTraceDone）；或它提到的 PR 全部合并 / 关闭（只等这些 PR 的行）
//	聊天：后续聊天看起来已处理（抽取时的 FollowUp；或 ChatTraceDone：同会话晚于 First 的结论 / 决策）；提到的 PR 合了也不算
//	记忆：本次读成功且该文件已不在「在途」里（只认消失，不判改写）
//	会话：没有了结信号，一直开着
func TraceDone(t *Trace, states map[string]string, lk TraceLookups, r *RepoResolver) string {
	switch t.Source {
	case SrcPR:
		if t.PR != "" {
			if why := PRCloseReason([]string{t.PR}, states); why != "" {
				return why
			}
		}
	case SrcLedger:
		if lk.Ledger != nil {
			content, missing, err := lk.Ledger(t.File)
			switch {
			case missing:
				return "台账文件已不存在"
			case err == nil:
				if done, why := LedgerTraceDone(t, content, r); done {
					return why
				}
			}
		}
		if why := PRCloseReason(t.PRs, states); why != "" {
			return "台账行所等的" + why
		}
	case SrcChat:
		if t.FollowUp != "" {
			return "聊天后续已处理：" + Trunc(t.FollowUp, 60)
		}
		if lk.Chat != nil && t.ConvHash != "" {
			if later, err := lk.Chat(t.ConvHash, t.First); err == nil {
				if why := ChatTraceDone(t, later, r); why != "" {
					return why
				}
			}
		}
	case SrcMemory:
		if lk.Memory != nil && t.File != "" {
			if inFlight, known := lk.Memory(t.File); known && !inFlight {
				return "记忆已不在在途：" + t.File
			}
		}
	}
	return ""
}

// ChatTraceDone：同一会话里晚于痕迹 First 的结论 / 决策，与痕迹正文相似（≥ followThreshold）或提到同一个 PR，就算处理了。
// 与抽取时的 MarkFollowUp 同口径，只是不受 3 天窗口限制；会话是整个飞书群，不要求相关会让群里任何一条结论都关掉它。
func ChatTraceDone(t *Trace, later []ChatItem, r *RepoResolver) string {
	for _, l := range later {
		if l.ConvHash != t.ConvHash || l.Date <= t.First || (l.Kind != "conclusion" && l.Kind != "decision") {
			continue
		}
		related := Similarity(l.Text, t.Title) >= followThreshold
		if !related && len(t.PRs) > 0 {
			ref := Candidate{Source: SrcChat, Title: l.Text + " " + strings.Join(l.Refs, " ")}
			related = len(intersect(CandPRs(ref, r), t.PRs)) > 0
		}
		if related {
			return "同会话后来有结论：" + Trunc(l.Date+" "+l.Text, 60)
		}
	}
	return ""
}

// ItemCloseReason 是事项关闭判定：每条痕迹都已了结才关，原因是各痕迹了结原因合起来；有一条开着就不关。
func ItemCloseReason(it *Item) string {
	if len(it.Traces) == 0 {
		return ""
	}
	var reasons []string
	for _, t := range it.Traces {
		if t.Done == "" {
			return ""
		}
		reasons = append(reasons, t.Done)
	}
	return "全部痕迹已了结：" + strings.Join(dedupe(reasons), "；")
}

// ---------- 小工具 ----------

func dedupe(ss []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range ss {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func unionStr(a, b []string) []string {
	return dedupe(append(append([]string(nil), a...), b...))
}

func intersect(a, b []string) []string {
	var out []string
	for _, x := range a {
		if containsStr(b, x) {
			out = append(out, x)
		}
	}
	return out
}
