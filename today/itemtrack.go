package today

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kaitao94/work-kg/people"
	"github.com/kaitao94/work-kg/sessions"
	"github.com/kaitao94/work-kg/store"
)

// ---------- PR 状态 ----------

// PRState 是一个 PR 查到的状态；Err 非空 = 查失败（不阻断，只记下）。
type PRState struct {
	State    string // OPEN / MERGED / CLOSED
	MergedAt string
	ClosedAt string
	Err      string
}

// PRStateSource 批量查 PR 状态（key = owner/repo#N）。单个失败只进对应 Err。
type PRStateSource interface {
	PRStates(ctx context.Context, keys []string) map[string]PRState
}

// GhPRState 用 `gh pr view N -R owner/repo --json state,mergedAt,closedAt` 查（含别人的 PR），并发、每个有超时。
type GhPRState struct {
	Run         people.Runner
	Timeout     time.Duration // 单个超时，默认 20s
	Concurrency int           // 默认 4
}

func (g GhPRState) PRStates(ctx context.Context, keys []string) map[string]PRState {
	run := g.Run
	if run == nil {
		run = people.ExecRunner
	}
	timeout := g.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	conc := g.Concurrency
	if conc <= 0 {
		conc = 4
	}
	out := map[string]PRState{}
	var mu sync.Mutex
	set := func(k string, st PRState) { // 主循环与各 goroutine 都写 out，一律加锁
		mu.Lock()
		out[k] = st
		mu.Unlock()
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, conc)
	for _, k := range keys {
		repo, num, ok := strings.Cut(k, "#")
		if !ok || !strings.Contains(repo, "/") {
			set(k, PRState{Err: "仓名认不出（短写对上多个仓），查不了"})
			continue
		}
		if _, err := strconv.Atoi(num); err != nil {
			set(k, PRState{Err: "PR 号不是数字"})
			continue
		}
		wg.Add(1)
		go func(k, repo, num string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			st := PRState{}
			func() {
				defer func() {
					if p := recover(); p != nil {
						st.Err = fmt.Sprintf("panic: %v", p)
					}
				}()
				cctx, cancel := context.WithTimeout(ctx, timeout)
				defer cancel()
				b, err := run(cctx, "gh", "pr", "view", num, "-R", repo, "--json", "state,mergedAt,closedAt")
				if err != nil {
					st.Err = Trunc(err.Error(), 100)
					return
				}
				var v struct {
					State    string `json:"state"`
					MergedAt string `json:"mergedAt"`
					ClosedAt string `json:"closedAt"`
				}
				if err := json.Unmarshal(b, &v); err != nil || v.State == "" {
					st.Err = "解析 gh pr view 失败"
					return
				}
				st.State, st.MergedAt, st.ClosedAt = strings.ToUpper(v.State), v.MergedAt, v.ClosedAt
			}()
			set(k, st)
		}(k, repo, num)
	}
	wg.Wait()
	return out
}

// ---------- 模型配对 ----------

// ItemMatcher 判新候选是不是某个未关闭事项（或另一条新候选）；真实实现调模型，测试里换假的。
type ItemMatcher interface {
	MatchItems(ctx context.Context, in MatchInput, u *sessions.Usage) ([]MatchPair, error)
}

// MatchSystemPrompt 是事项配对提示词。
func MatchSystemPrompt(me string) string {
	return `你在帮一位后端负责人把今天的待办候选对到已有的「事项」上，文中「我」= ` + me + `。
「事项」是跨天跟踪的一件具体的事；「新候选」是今天新冒出来、按编号和 PR 没对上任何事项的条目。
对每条新候选判断：它说的是不是某个事项的同一件事（同一个具体待办 / 同一个要拍板的点 / 同一个 PR），或者与另一条新候选是同一件新事。

规则：
- 只能用给出的 id：事项填 it- 或 new 开头的事项 id；两条新候选是同一件事时填另一条的 c 编号
- 同一话题、同一功能线不等于同一件事：要是同一个具体动作或同一个待定点才配；拿不准就不配
- 候选和事项都写了 PR 时，PR 必须完全一致才配；只有一边写了 PR 的可以配
- 没有可配的就不输出那条；一条候选最多配一个`
}

// MatchPayload 拼用户消息（只有抽取后的一句话，不含聊天原文）。
func MatchPayload(in MatchInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "今天：%s\n\n未关闭事项：\n", in.Today)
	for _, it := range in.Items {
		fmt.Fprintf(&b, "%s %s%s%s\n", it.ID, it.Title, whoSuffix(it.Who), prSuffix(it.PRs))
	}
	if len(in.Items) == 0 {
		b.WriteString("（无）\n")
	}
	b.WriteString("\n新候选：\n")
	for _, c := range in.Cands {
		fmt.Fprintf(&b, "%s %s%s%s\n", c.Key, c.Title, whoSuffix(c.Who), prSuffix(c.PRs))
	}
	return b.String()
}

func whoSuffix(who []string) string {
	if len(who) == 0 {
		return ""
	}
	return "（人：" + strings.Join(who, "、") + "）"
}

func prSuffix(prs []string) string {
	if len(prs) == 0 {
		return ""
	}
	return "（PR：" + strings.Join(prs, "、") + "）"
}

var matchSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"pairs"},
	"properties": map[string]any{
		"pairs": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"cand", "item"},
				"properties": map[string]any{
					"cand": map[string]any{"type": "string"},
					"item": map[string]any{"type": "string"},
				},
			},
		},
	},
}

// ModelItemMatcher 复用网关客户端调一次模型。
type ModelItemMatcher struct {
	X  *sessions.Extractor
	Me string
}

func (m ModelItemMatcher) MatchItems(ctx context.Context, in MatchInput, u *sessions.Usage) ([]MatchPair, error) {
	raw, err := m.X.JSON(ctx, MatchSystemPrompt(m.Me), MatchPayload(in), matchSchema, u)
	if err != nil {
		return nil, err
	}
	return ParseMatchOutput(raw)
}

// ParseMatchOutput 解析模型输出。
func ParseMatchOutput(raw []byte) ([]MatchPair, error) {
	var out struct {
		Pairs []MatchPair `json:"pairs"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("解析配对输出: %w", err)
	}
	return out.Pairs, nil
}

// ---------- 图 ----------

// ItemGraph 把全部事项整体写进图（来源 items）。
type ItemGraph interface {
	WriteItems(ctx context.Context, items []*Item, today string, personOf func(string) string) error
}

// GraphItems 用 store 写；TRACKS 只连到图里已有的节点。
type GraphItems struct{ Store *store.Store }

// ItemsRepo 是图里事项的来源名。
const ItemsRepo = "items"

func (g GraphItems) WriteItems(ctx context.Context, items []*Item, today string, personOf func(string) string) error {
	var ids []string
	for _, it := range items {
		for _, t := range it.Traces {
			if t.NodeID != "" {
				ids = append(ids, t.NodeID)
			}
		}
		for _, w := range it.Who {
			if p := personOf(w); p != "" {
				ids = append(ids, people.PPerson+p)
			}
		}
	}
	exists := map[string]bool{}
	ids = dedupe(ids)
	for i := 0; i < len(ids); i += 400 {
		j := min(i+400, len(ids))
		chunk := ids[i:j]
		args := make([]any, len(chunk))
		for k, id := range chunk {
			args[k] = id
		}
		rows, err := g.Store.DB.QueryContext(ctx, `SELECT id FROM nodes WHERE id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")+`)`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			exists[id] = true
		}
		rows.Close()
	}
	nodes, edges := BuildItemGraph(items, today, personOf, func(id string) bool { return exists[id] })
	return g.Store.Replace(ItemsRepo, nodes, edges)
}

// BuildItemGraph 是纯函数：每个事项一个 item 节点（正文含状态、历史、全部痕迹，kg_item 直接读它），
// item -MENTIONS-> person、item -TRACKS-> 已有的 chatitem / 会话待办节点（exists 判断目标在不在图里）。
func BuildItemGraph(items []*Item, today string, personOf func(string) string, exists func(string) bool) ([]store.Node, []store.Edge) {
	var nodes []store.Node
	var edges []store.Edge
	for _, it := range items {
		id := "item:" + it.ID
		nodes = append(nodes, store.Node{ID: id, Kind: "item", Name: it.ID + " " + it.Title, Repo: ItemsRepo, Text: ItemText(it, today)})
		seen := map[string]bool{}
		for _, w := range it.Who {
			p := personOf(w)
			if p == "" || seen[p] || !exists(people.PPerson+p) {
				continue
			}
			seen[p] = true
			edges = append(edges, store.Edge{Src: id, Dst: people.PPerson + p, Kind: "MENTIONS", Evidence: it.ID})
		}
		for _, t := range it.Traces {
			if t.NodeID == "" || seen[t.NodeID] || !exists(t.NodeID) {
				continue
			}
			seen[t.NodeID] = true
			edges = append(edges, store.Edge{Src: id, Dst: t.NodeID, Kind: "TRACKS", Evidence: traceLoc(t)})
		}
	}
	return nodes, edges
}

func traceLoc(t *Trace) string {
	if t.File != "" && t.Line > 0 {
		return fmt.Sprintf("%s:%d", t.File, t.Line)
	}
	if t.File != "" {
		return t.File
	}
	for _, l := range t.Links {
		if l.URL != "" {
			return l.URL
		}
	}
	return t.Source
}

// ItemText 是事项的完整文字（图节点正文 / kg_item 输出）。
func ItemText(it *Item, today string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s 【%s】%s\n", it.ID, it.Status, it.Title)
	days := DaysOpen(it.Opened, today)
	if it.Status == StDone && it.ClosedOn != "" {
		days = DaysOpen(it.Opened, it.ClosedOn)
	}
	fmt.Fprintf(&b, "首次出现 %s · 最近出现 %s · 已挂 %d 天（截至 %s）\n", it.Opened, it.LastSeen, days, today)
	if it.Status == StDone {
		fmt.Fprintf(&b, "关闭：%s %s\n", it.ClosedOn, it.CloseReason)
	}
	if len(it.Who) > 0 {
		fmt.Fprintf(&b, "人：%s\n", strings.Join(it.Who, "、"))
	}
	if len(it.PRs) > 0 {
		var ps []string
		for _, p := range it.PRs {
			s := it.PRStates[p]
			if s == "" {
				s = "状态未知"
			}
			ps = append(ps, p+" "+s)
		}
		fmt.Fprintf(&b, "PR：%s\n", strings.Join(ps, "；"))
	}
	b.WriteString("状态历史：\n")
	for _, h := range it.History {
		from := h.From
		if from == "" {
			from = "（无）"
		}
		fmt.Fprintf(&b, "- %s %s → %s：%s\n", h.Date, from, h.To, h.Reason)
	}
	fmt.Fprintf(&b, "挂接痕迹（%d）：\n", len(it.Traces))
	for _, t := range it.Traces {
		span := t.First
		if t.Last != t.First {
			span += "~" + t.Last
		}
		fmt.Fprintf(&b, "- [%s] %s · %s · %s · %s", t.Source, t.Where, span, Trunc(t.Title, 120), traceLoc(t))
		if len(t.Who) > 0 {
			fmt.Fprintf(&b, " · 人：%s", strings.Join(t.Who, "、"))
		}
		if t.Done != "" {
			fmt.Fprintf(&b, " · 已了结：%s", t.Done)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// ---------- 编排 ----------

// ItemTracker 是事项跟踪的配置；Runner.Items 为 nil 时不跟踪。
type ItemTracker struct {
	Path     string        // items.json
	Matcher  ItemMatcher   // nil = 文本兜底
	PRState  PRStateSource // nil = 不按 PR 关闭
	Graph    ItemGraph     // nil = 不写图
	ReadFile func(string) ([]byte, error)
	LockWait time.Duration // 等 items.json.lock 的上限；0 = DefaultItemsLockWait
}

// DefaultItemsLockWait 是两个 kg today 同时跑时，后一个等前一个写完 items.json 的上限。
const DefaultItemsLockWait = 60 * time.Second

// TrackEnv 是 Track 判痕迹了结要用的、本次清单已经取到的来源。
type TrackEnv struct {
	Chats    ChatSource      // nil = 聊天痕迹只按抽取时的 FollowUp 了结
	MemoryOK bool            // 本次记忆源读成功；false 时不按记忆了结
	Memory   map[string]bool // 本次「在途」里的记忆文件名
}

// ItemsOutcome 是一次跟踪的结果。
type ItemsOutcome struct {
	Book    *Book
	ItemOf  map[string]*Item // 候选 Key → 事项
	Closed  []*Item          // 关闭日期是今天的（同一天重跑也列全）
	Note    string
	Stale   bool // 传入日期早于账本 LastRun：只算不写
	MemDone int  // 本次因记忆消失了结的痕迹条数
}

// Lock 对 items.json.lock 加排他 flock（Track→Save 全程持有），拿不到就每 200ms 重试，最多等 LockWait。
// 返回的 unlock 必须调用；进程退出时内核也会释放。
func (t *ItemTracker) Lock(ctx context.Context) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(t.Path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(t.Path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("开锁文件: %w", err)
	}
	wait := t.LockWait
	if wait <= 0 {
		wait = DefaultItemsLockWait
	}
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			f.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, fmt.Errorf("items.json 被另一个 kg today 占用，等了 %s 仍拿不到锁", wait)
			}
			return nil, fmt.Errorf("锁 items.json: %w", err)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// Track 读账本、挂候选、查 PR / 台账 / 聊天 / 记忆、算状态（不写盘）。账本读不了返回错误（调用方跳过事项，不覆盖文件）。
func (t *ItemTracker) Track(ctx context.Context, today string, cands []Candidate, r *RepoResolver, model PairFinder, env TrackEnv) (*ItemsOutcome, error) {
	bk, err := LoadBook(t.Path)
	if err != nil {
		return nil, err
	}
	stale := bk.LastRun != "" && today < bk.LastRun
	if !stale {
		bk.LastRun = today
	}
	res := AssignItems(bk, cands, r, today, model)
	newAct, _, skipped := ApplyAssign(res, cands, r, today)
	created := map[*Item]bool{}
	for _, it := range res.Created {
		created[it] = true
	}
	// 要判的：没关的、今天新建的、已关但有新动静的
	var todo []*Item
	for _, it := range bk.Items {
		if it.Status != StDone || created[it] || newAct[it] != "" {
			todo = append(todo, it)
		}
	}
	// PR 状态：批量查开着的痕迹在等的 PR
	var keys []string
	for _, it := range todo {
		for _, tr := range it.Traces {
			if tr.Done == "" {
				keys = append(keys, waitPRs(tr)...)
			}
		}
	}
	keys = dedupe(keys)
	sort.Strings(keys)
	prNote := ""
	if t.PRState != nil && len(keys) > 0 {
		states := t.PRState.PRStates(ctx, keys)
		failed := 0
		for _, it := range todo {
			for _, p := range it.PRs {
				st, ok := states[p]
				if !ok {
					continue // 这次没查（等它的痕迹已了结）
				}
				if st.Err != "" {
					failed++
					continue
				}
				if it.PRStates == nil {
					it.PRStates = map[string]string{}
				}
				it.PRStates[p] = st.State
			}
		}
		prNote = fmt.Sprintf("查 PR %d 个", len(keys))
		if failed > 0 {
			prNote += fmt.Sprintf("（%d 处查不到，状态留空不据此关闭）", failed)
		}
	}
	// 逐条痕迹判了结（PR / 台账 / 聊天各自的信号，见 TraceDone）
	read := t.ReadFile
	if read == nil {
		read = os.ReadFile
	}
	type ledgerFile struct {
		content string
		missing bool
		err     error
	}
	files := map[string]ledgerFile{}
	lookup := func(file string) (string, bool, error) {
		f, ok := files[file]
		if !ok {
			b, err := read(file)
			switch {
			case err == nil:
				f.content = string(b)
			case errors.Is(err, fs.ErrNotExist):
				f.missing = true
			default:
				f.err = err
			}
			files[file] = f
		}
		return f.content, f.missing, f.err
	}
	lk := TraceLookups{Ledger: lookup}
	// 聊天：开着且没有 FollowUp 的痕迹，按需一次取「最早 First ~ 今天」的全部聊天条目（不限清单的 3 天窗口）
	chatNote := ""
	if env.Chats != nil {
		from := ""
		for _, it := range todo {
			for _, tr := range it.Traces {
				if tr.Done == "" && tr.Source == SrcChat && tr.FollowUp == "" && tr.ConvHash != "" && (from == "" || tr.First < from) {
					from = tr.First
				}
			}
		}
		if from != "" {
			items, err := env.Chats.ChatItems(ctx, from, today)
			if err != nil {
				chatNote = "聊天痕迹查后续失败（不据此了结）：" + Trunc(err.Error(), 80)
			}
			lk.Chat = func(conv, after string) ([]ChatItem, error) {
				if err != nil {
					return nil, err
				}
				var out []ChatItem
				for _, c := range items {
					if c.ConvHash == conv { // 日期晚于 First 由 ChatTraceDone 判
						out = append(out, c)
					}
				}
				return out, nil
			}
		}
	}
	if env.MemoryOK {
		lk.Memory = func(file string) (bool, bool) { return env.Memory[file], true }
	}
	out := &ItemsOutcome{Book: bk, ItemOf: res.ItemOf, Stale: stale}
	for _, it := range todo {
		for _, tr := range it.Traces {
			if tr.Done != "" {
				continue
			}
			if why := TraceDone(tr, it.PRStates, lk, r); why != "" {
				tr.Done, tr.DoneOn = why, today
				if tr.Source == SrcMemory {
					out.MemDone++
				}
			}
		}
	}
	// 状态
	for _, it := range todo {
		closeReason := ItemCloseReason(it)
		wm, dg, we := Signals(it)
		cur := it.Status
		firstDay := len(it.History) > 0 && it.History[0].Date == today
		next, why := NextStatus(StatusInput{Cur: cur, IsNew: created[it], FirstDay: firstDay, NewActivity: newAct[it], CloseReason: closeReason,
			WaitingMe: wm, Doing: dg, WaitingElse: we})
		if next == cur && why == "" {
			continue
		}
		it.History = append(it.History, StatusChange{Date: today, From: cur, To: next, Reason: why})
		it.Status = next
		switch {
		case next == StDone && cur != StDone:
			it.ClosedOn, it.CloseReason = today, closeReason
		case cur == StDone && next != StDone:
			it.ClosedOn, it.CloseReason = "", ""
		}
	}
	open := 0
	for _, it := range bk.Items {
		switch {
		case it.Status != StDone:
			open++
		case it.ClosedOn == today:
			out.Closed = append(out.Closed, it)
		}
	}
	st := res.Stats
	out.Note = fmt.Sprintf("共 %d 件，未关 %d 件；今天新建 %d、今天关掉 %d；挂接：强键 %d、模型 %d、文本 %d",
		len(bk.Items), open, len(res.Created), len(out.Closed), st.Strong, st.Model, st.Text)
	if st.Merged > 0 || skipped > 0 {
		out.Note += fmt.Sprintf("；同一痕迹已挂别件：并入 %d、不重复挂 %d", st.Merged, skipped)
	}
	if out.MemDone > 0 {
		out.Note += fmt.Sprintf("；记忆在途消失了结 %d 条", out.MemDone)
	}
	out.Note = joinNote(out.Note, joinNote(st.ModelNote, joinNote(prNote, chatNote)))
	return out, nil
}

// Save 写 items.json 与图；dry 时不该调。
func (t *ItemTracker) Save(ctx context.Context, bk *Book, today string, personOf func(string) string) error {
	if err := SaveBook(t.Path, bk); err != nil {
		return fmt.Errorf("写 items.json: %w", err)
	}
	if t.Graph != nil {
		if err := t.Graph.WriteItems(ctx, bk.Items, today, personOf); err != nil {
			return fmt.Errorf("事项写图: %w", err)
		}
	}
	return nil
}

// ItemView 是日报里一条候选 / 一件已关事项要带的事项信息。
type ItemView struct {
	ID          string
	Title       string
	Opened      string
	Days        int
	Status      string
	ClosedOn    string
	CloseReason string
	Who         []string
	Links       []Link
}

// ViewOf 是事项在 today 这天的展示信息（已完成的天数截到关闭那天）。
func ViewOf(it *Item, today string) ItemView {
	end := today
	if it.Status == StDone && it.ClosedOn != "" {
		end = it.ClosedOn
	}
	v := ItemView{ID: it.ID, Title: it.Title, Opened: it.Opened, Days: DaysOpen(it.Opened, end), Status: it.Status,
		ClosedOn: it.ClosedOn, CloseReason: it.CloseReason, Who: it.Who}
	seen := map[string]bool{}
	for _, t := range it.Traces {
		for _, l := range t.Links {
			if l.URL != "" && !seen[l.URL] {
				seen[l.URL] = true
				v.Links = append(v.Links, l)
			}
		}
	}
	return v
}
