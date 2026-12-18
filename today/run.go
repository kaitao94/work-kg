package today

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kaitao94/work-kg/people"
	"github.com/kaitao94/work-kg/sessions"
)

// 时间窗口。
const (
	ChatWindowDays    = 3  // 待办 / 等我回复看最近几天的聊天抽取
	PeopleWindowDays  = 7  // 人员动态看最近几天
	SessionWindowDays = 3  // 会话待办看最近几天活跃的会话
	maxLedgerPerFile  = 3  // 每份台账最多取最近几行
	maxDecisions      = 5  // 昨日进度里列几条聊天决策
	maxChatTodos      = 20 // 聊天待办最多进候选几条
)

// Runner 串起一天的清单：并发读各数据源 → 汇总候选 → 排序 → 渲染 → 写文件。
type Runner struct {
	People   *people.File
	Chats    ChatSource
	PRs      PRSource
	Ledgers  LedgerSource
	Memory   MemorySource
	Progress ProgressSource
	Sessions SessionSource
	Members  MembersSource
	Ranker   Ranker       // nil = 只用规则
	RankName string       // 展示用，如模型名
	Items    *ItemTracker // nil = 不跟踪事项

	Loc       *time.Location
	ReportDir string
	Dry       bool
	Out       io.Writer
	PriceIn   float64 // 美元 / 百万 token
	PriceOut  float64

	Usage sessions.Usage
}

// Result 是一次运行的结果。
type Result struct {
	Date       string
	ReportPath string
	JSONPath   string
	Markdown   string
	JSON       []byte
	Sections   map[string]int
	Statuses   []SourceStatus
	CostUSD    float64
}

type gathered struct {
	chats    []ChatItem
	prs      []BoardPR
	ledgers  []LedgerLine
	memory   []MemoryLine
	memDir   string
	progress *Progress
	sessions []SessionTodo
	status   map[string]*SourceStatus
}

// 数据源状态的固定顺序。
var sourceOrder = []string{"聊天抽取", "PR 看板", "台账", "记忆在途", "昨日进度", "会话待办", "飞书群成员", "事项", "排序"}

func (r *Runner) out() io.Writer {
	if r.Out == nil {
		return io.Discard
	}
	return r.Out
}

// Run 生成 date（YYYY-MM-DD，Asia/Shanghai）的清单。单源失败只进数据源状态；只有写文件失败返回 error。
func (r *Runner) Run(ctx context.Context, date string) (*Result, error) {
	loc := r.Loc
	if loc == nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	day, err := time.ParseInLocation(DateLayout, date, loc)
	if err != nil {
		return nil, fmt.Errorf("日期 %q 不是 YYYY-MM-DD: %w", date, err)
	}
	g := r.gather(ctx, day)

	match := people.NewMatcher(r.People)
	names := map[string]string{}
	for _, p := range r.People.People {
		names[p.ID] = p.Name
	}
	login := func(l string) string {
		if id := match.Match(l); id != "" && names[id] != "" {
			return names[id]
		}
		return l
	}

	// 聊天：近 3 天去重、标「可能已处理」
	chatFrom := AddDays(date, -ChatWindowDays)
	var recent []ChatItem
	for _, it := range g.chats {
		if it.Date >= chatFrom {
			recent = append(recent, it)
		}
	}
	recent = MarkFollowUp(DedupeChat(recent))
	if s := g.status["聊天抽取"]; s.OK {
		s.Count = len(recent)
		s.Note = fmt.Sprintf("近 %d 天 %d 条，去重后 %d 条", ChatWindowDays, countSince(g.chats, chatFrom), len(recent))
		if days := chatDays(g.chats, chatFrom); len(days) == 0 {
			s.Note += "；图里没有这几天的 chats-日期 来源（kg chats 没跑？）"
		} else {
			s.Note += "；有数据的日子：" + strings.Join(days, "、")
		}
	}

	cands := BuildCandidates(CandInput{
		Today: date, Chats: recent, PRs: g.prs, Ledgers: g.ledgers, Memory: g.memory, MemDir: g.memDir,
		Sessions: g.sessions, Match: match, Me: r.People.Me, Login: login,
	})
	// 跨来源合并：同一个 PR / 同一条聊天消息只留一条
	var seenRepos []string
	for _, p := range g.prs {
		seenRepos = append(seenRepos, p.Repo)
	}
	if g.progress != nil {
		for _, m := range g.progress.Merged {
			seenRepos = append(seenRepos, m.Repo)
		}
	}
	before := len(cands)
	resolver := NewRepoResolver(r.People.Repos, seenRepos)
	cands = MergeCandidates(cands, resolver)
	mergedN := before - len(cands)

	// 事项：挂到跨天编号上、判关闭；已完成的不再进待办
	itemOf, closed := map[string]ItemView{}, []ItemView(nil)
	if r.Items != nil {
		cands, itemOf, closed = r.trackItems(ctx, date, cands, resolver, match, g)
	}

	// 人员动态：近 7 天聊天 + 活跃群成员
	groupName := map[string]string{}
	var chatIDs []string
	for _, it := range g.chats {
		if it.ChatID != "" && it.ConvKind == "飞书群" {
			if _, ok := groupName[it.ChatID]; !ok {
				chatIDs = append(chatIDs, it.ChatID)
			}
			groupName[it.ChatID] = it.Conv
		}
	}
	sort.Strings(chatIDs)
	members := map[string][]string{}
	mst := &SourceStatus{Name: "飞书群成员", OK: true}
	g.status[mst.Name] = mst
	if r.Members != nil && len(chatIDs) > 0 {
		ms, note, err := safeMembers(ctx, r.Members, chatIDs)
		mst.Note = note
		if err != nil {
			mst.OK, mst.Note = false, joinNote(note, err.Error())
		}
		members = ms
		mst.Count = len(ms)
	} else if r.Members == nil {
		mst.Note = "未配置"
	} else {
		mst.Note = "近 7 天没有飞书群条目"
	}
	newPeople, topPeople, evidence := PeopleDynamics(PeopleInput{
		Items: g.chats, Members: members, Match: match, Me: r.People.Me, Names: names, GroupName: groupName,
	})

	// 排序：规则先排，取前 MaxModelCands 条给模型；模型失败或没给出有效 id 退回规则
	rst := &SourceStatus{Name: "排序", OK: true, Count: len(cands)}
	g.status[rst.Name] = rst
	mergeNote := ""
	if mergedN > 0 {
		mergeNote = fmt.Sprintf("；跨来源合并掉 %d 条重复", mergedN)
	}
	ranked := RuleRank(cands)
	if len(ranked) > MaxModelCands {
		ranked = ranked[:MaxModelCands]
	}
	top := RuleTop(cands)
	rankBy := "规则"
	switch {
	case r.Dry:
		rst.Note = "-dry 不调模型，用规则"
	case r.Ranker == nil:
		rst.Note = "未配置模型，用规则"
	case len(cands) == 0:
		rst.Note = "没有候选"
	default:
		res, err := safeRank(ctx, r.Ranker, RankInput{Today: date, Cands: ranked, NewPeople: newPeople, Evidence: evidence}, &r.Usage)
		picks := ValidatePicks(res.Top, ranked)
		switch {
		case err != nil:
			rst.OK, rst.Note = false, "模型失败，退回规则："+Trunc(err.Error(), 100)
			rankBy = "规则（模型失败）"
		case len(picks) == 0:
			rst.OK, rst.Note = false, "模型没给出有效 id，退回规则"
			rankBy = "规则（模型输出无效）"
		default:
			top = picks
			rankBy = "模型 " + r.RankName
			if res.Cached {
				rankBy += "（缓存）"
			}
			rst.Note = fmt.Sprintf("模型给出 %d 条，有效 %d 条", len(res.Top), len(picks))
			for i := range newPeople {
				newPeople[i].Role = res.Roles[newPeople[i].Name]
			}
		}
	}

	rst.Note += mergeNote

	// 昨日进度：窗口 = [上一个工作日 0 点, 今天 0 点)，周一回看到上周五。
	// 聊天里「看起来已处理」只收处理发生在窗口内的（更早处理过的不算昨天的进度），「定下的」同口径。
	progFrom := PrevWorkday(day).Format(DateLayout)
	progLabel := progFrom
	if last := AddDays(date, -1); last != progFrom {
		progLabel = progFrom + " ~ " + last
	}
	inProg := func(d string) bool { return d >= progFrom && d < date }
	var done, decided []ChatItem
	for _, it := range recent {
		if it.FollowUp != "" && inProg(it.FollowOn) {
			done = append(done, it)
		}
		if inProg(it.Date) && it.Kind == "decision" && len(decided) < maxDecisions {
			decided = append(decided, it)
		}
	}

	cost := float64(r.Usage.Input)/1e6*r.PriceIn + float64(r.Usage.Output)/1e6*r.PriceOut
	var statuses []SourceStatus
	for _, n := range sourceOrder {
		if s, ok := g.status[n]; ok {
			statuses = append(statuses, *s)
		}
	}
	rep := Report{
		Date: date, Weekday: WeekdayCN(day), Cands: cands, Top: top, RankBy: rankBy, Yesterday: progLabel,
		Progress: g.progress, ChatDone: done, ChatDecid: decided, NewPeople: newPeople, TopPeople: topPeople,
		Statuses: statuses, CostUSD: cost, Items: itemOf, Closed: closed,
	}
	md, js := Render(rep)
	res := &Result{Date: date, Markdown: md, JSON: js, Statuses: statuses, CostUSD: cost, Sections: SectionCounts(MakeLayout(cands, top), rep)}
	if r.Dry || r.ReportDir == "" {
		fmt.Fprint(r.out(), md)
		return res, nil
	}
	if err := ensureDir(r.ReportDir); err != nil {
		return nil, err
	}
	res.ReportPath = filepath.Join(r.ReportDir, date+".md")
	res.JSONPath = filepath.Join(r.ReportDir, date+".json")
	if err := os.WriteFile(res.ReportPath, []byte(md), 0o644); err != nil {
		return nil, fmt.Errorf("写日报: %w", err)
	}
	if err := os.WriteFile(res.JSONPath, js, 0o644); err != nil {
		return nil, fmt.Errorf("写 JSON: %w", err)
	}
	return res, nil
}

// gather 并发读各数据源；每个源 panic / 出错都只记进状态。
func (r *Runner) gather(ctx context.Context, day time.Time) *gathered {
	date := day.Format(DateLayout)
	g := &gathered{status: map[string]*SourceStatus{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	run := func(name string, enabled bool, f func() (int, string, error)) {
		st := &SourceStatus{Name: name}
		g.status[name] = st
		if !enabled {
			st.OK, st.Note = false, "未配置"
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			var n int
			var note string
			var err error
			func() {
				defer func() {
					if p := recover(); p != nil {
						err = fmt.Errorf("panic: %v", p)
					}
				}()
				n, note, err = f()
			}()
			mu.Lock()
			defer mu.Unlock()
			st.OK, st.Count, st.Note = err == nil, n, note
			if err != nil {
				st.Note = joinNote(note, Trunc(err.Error(), 160))
			}
		}()
	}
	run("聊天抽取", r.Chats != nil, func() (int, string, error) {
		items, err := r.Chats.ChatItems(ctx, AddDays(date, -PeopleWindowDays), date)
		mu.Lock()
		g.chats = items
		mu.Unlock()
		return len(items), "", err
	})
	run("PR 看板", r.PRs != nil, func() (int, string, error) {
		prs, note, err := r.PRs.PRs(ctx)
		n := 0
		for _, p := range prs {
			if _, _, ok := PRKind(p); ok {
				n++
			}
		}
		mu.Lock()
		g.prs = prs
		mu.Unlock()
		return n, joinNote(fmt.Sprintf("看板 %d 个 PR，要我动手 %d 个", len(prs), n), note), err
	})
	run("台账", r.Ledgers != nil, func() (int, string, error) {
		ls, note, err := r.Ledgers.Ledgers(ctx, day)
		mu.Lock()
		g.ledgers = ls
		mu.Unlock()
		return len(ls), note, err
	})
	run("记忆在途", r.Memory != nil, func() (int, string, error) {
		ms, dir, err := r.Memory.Memory(ctx)
		mu.Lock()
		g.memory, g.memDir = ms, dir
		mu.Unlock()
		return len(ms), "", err
	})
	run("昨日进度", r.Progress != nil, func() (int, string, error) {
		p, err := r.Progress.Progress(ctx, PrevWorkday(day), day)
		mu.Lock()
		g.progress = p
		mu.Unlock()
		if p == nil {
			return 0, "", err
		}
		return progressCount(p), strings.Join(p.Problems, "；"), err
	})
	run("会话待办", r.Sessions != nil, func() (int, string, error) {
		ts, note, err := r.Sessions.SessionTodos(ctx, day.AddDate(0, 0, -SessionWindowDays))
		mu.Lock()
		g.sessions = ts
		mu.Unlock()
		return len(ts), note, err
	})
	wg.Wait()
	return g
}

// trackItems 跑事项跟踪：失败只进「事项」状态、清单照出（候选不带编号）；-dry 不调模型、不写 items.json 与图。
func (r *Runner) trackItems(ctx context.Context, date string, cands []Candidate, resolver *RepoResolver, match people.Matcher,
	g *gathered) ([]Candidate, map[string]ItemView, []ItemView) {
	st := &SourceStatus{Name: "事项", OK: true}
	g.status[st.Name] = st
	var finder PairFinder
	if !r.Dry && r.Items.Matcher != nil {
		finder = func(in MatchInput) ([]MatchPair, error) { return safeMatch(ctx, r.Items.Matcher, in, &r.Usage) }
	}
	// 非 dry：Track→Save 全程持 items.json.lock，两个 kg today 同时跑不会互相覆盖；拿不到锁只跳过事项这一步，清单照出
	if !r.Dry {
		unlock, err := r.Items.Lock(ctx)
		if err != nil {
			st.OK, st.Note = false, Trunc(err.Error(), 200)
			return cands, map[string]ItemView{}, nil
		}
		defer unlock()
	}
	env := TrackEnv{Chats: r.Chats}
	if ms := g.status["记忆在途"]; ms != nil && ms.OK && r.Memory != nil {
		env.MemoryOK, env.Memory = true, map[string]bool{}
		for _, m := range g.memory {
			env.Memory[m.File] = true
		}
	}
	out, err := safeTrack(ctx, r.Items, date, cands, resolver, finder, env)
	if err != nil {
		st.OK, st.Note = false, Trunc(err.Error(), 200)
		return cands, map[string]ItemView{}, nil
	}
	views := map[string]ItemView{}
	var keep []Candidate
	for _, c := range cands {
		it := out.ItemOf[c.Key]
		if it == nil {
			keep = append(keep, c)
			continue
		}
		if it.Status == StDone {
			continue // 已完成的不进待办
		}
		views[c.Key] = ViewOf(it, date)
		keep = append(keep, c)
	}
	var closed []ItemView
	for _, it := range out.Closed {
		closed = append(closed, ViewOf(it, date))
	}
	for _, it := range out.Book.Items {
		if it.Status != StDone {
			st.Count++
		}
	}
	st.Note = out.Note
	if hidden := len(cands) - len(keep); hidden > 0 {
		st.Note += fmt.Sprintf("；%d 条候选属于已完成事项，不进待办", hidden)
	}
	switch {
	case r.Dry:
		st.Note += "；-dry 不写 items.json 与图"
	case out.Stale:
		msg := fmt.Sprintf("传入日期 %s 早于上次运行 %s，只算不写 items.json 与图", date, out.Book.LastRun)
		st.Note += "；" + msg
		fmt.Fprintln(r.out(), "事项："+msg)
	default:
		if err := r.Items.Save(ctx, out.Book, date, func(n string) string { return match.Match(n) }); err != nil {
			st.OK, st.Note = false, joinNote(st.Note, Trunc(err.Error(), 160))
		}
	}
	return keep, views, closed
}

func safeTrack(ctx context.Context, t *ItemTracker, date string, cands []Candidate, r *RepoResolver, f PairFinder, env TrackEnv) (out *ItemsOutcome, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return t.Track(ctx, date, cands, r, f, env)
}

func safeMatch(ctx context.Context, m ItemMatcher, in MatchInput, u *sessions.Usage) (ps []MatchPair, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return m.MatchItems(ctx, in, u)
}

func safeMembers(ctx context.Context, m MembersSource, ids []string) (ms map[string][]string, note string, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return m.Members(ctx, ids)
}

func safeRank(ctx context.Context, rk Ranker, in RankInput, u *sessions.Usage) (res RankResult, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return rk.Rank(ctx, in, u)
}

func joinNote(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "；" + b
}

func countSince(items []ChatItem, from string) int {
	n := 0
	for _, it := range items {
		if it.Date >= from {
			n++
		}
	}
	return n
}

func chatDays(items []ChatItem, from string) []string {
	seen := map[string]bool{}
	var out []string
	for _, it := range items {
		if it.Date >= from && !seen[it.Date] {
			seen[it.Date] = true
			out = append(out, it.Date)
		}
	}
	sort.Strings(out)
	return out
}

func groupCount(m map[string][]Candidate) int {
	n := 0
	for _, cs := range m {
		n += len(cs)
	}
	return n
}

func progressCount(p *Progress) int {
	if p == nil {
		return 0
	}
	n := len(p.Merged)
	for _, r := range p.Repos {
		n += len(r.Commits)
	}
	return n
}

func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("建日报目录: %w", err)
	}
	readme := filepath.Join(dir, "README.md")
	if _, err := os.Stat(readme); os.IsNotExist(err) {
		return os.WriteFile(readme, []byte("# 每日工作\n\n`work-kg/bin/kg today` 每个工作日早上生成的「今天要干什么」清单（别人在等我 / 建议先做 / 其余待办 / 昨日进度 / 等我拍板 / 人员动态），按日期一个 .md，同名 .json 给飞书推送用；只含抽取条目，不含聊天原文。\n"), 0o644)
	}
	return nil
}

// ---------- 候选汇总 ----------

// CandInput 是汇总候选的输入。
type CandInput struct {
	Today    string
	Chats    []ChatItem // 已去重、已标后续
	PRs      []BoardPR
	Ledgers  []LedgerLine
	Memory   []MemoryLine
	MemDir   string
	Sessions []SessionTodo
	Match    people.Matcher
	Me       string
	Login    func(string) string // GitHub 登录名 → 姓名
}

// BuildCandidates 把各源汇总成候选并编号 c1、c2…（顺序：聊天、PR、会话、台账、记忆）。
func BuildCandidates(in CandInput) []Candidate {
	var out []Candidate
	days := func(since string) int {
		if since == "" {
			return -1
		}
		return DaysBetween(since, in.Today)
	}
	isMe := func(n string) bool {
		n = strings.TrimSpace(n)
		return n == "我" || (in.Me != "" && in.Match.Match(n) == in.Me)
	}
	chatTodos := 0
	for _, it := range in.Chats {
		var kind string
		switch {
		case it.Kind == "waiting":
			kind = KindWaiting
		case it.Kind == "todo" && isMe(it.Owner):
			if chatTodos >= maxChatTodos {
				continue
			}
			chatTodos++
			kind = KindTodo
		default:
			continue
		}
		who := it.People
		if len(who) == 0 && it.ConvKind == "飞书单聊" {
			who = []string{it.Conv}
		}
		where := it.Conv
		if it.ConvKind == "飞书单聊" {
			where = "单聊·" + it.Conv
		}
		var links []Link
		if it.Link != "" {
			links = []Link{{Text: "原消息", URL: it.Link}}
		}
		out = append(out, Candidate{Source: SrcChat, Kind: kind, Title: it.Text, Who: who, Where: where, Since: it.Date,
			Days: days(it.Date), Links: links, Waiting: kind == KindWaiting, FollowUp: it.FollowUp, NodeID: it.ID, ConvHash: it.ConvHash})
	}
	for _, p := range in.PRs {
		kind, label, ok := PRKind(p)
		if !ok {
			continue
		}
		where := fmt.Sprintf("%s#%d", shortRepo(p.Repo), p.Num)
		var who []string
		if p.Author != "" {
			name := p.Author
			if in.Login != nil {
				name = in.Login(p.Author)
			}
			who = []string{name}
		}
		out = append(out, Candidate{Source: SrcPR, Kind: kind, Title: where + " " + label + "：" + p.Title, Who: who, Where: where,
			Since: p.Created, Days: days(p.Created), Links: []Link{{Text: where, URL: prURL(p.Repo, p.Num)}}, Waiting: kind == KindPRReview})
	}
	for _, s := range in.Sessions {
		title := Trunc(s.Session, 30)
		out = append(out, Candidate{Source: SrcSession, Kind: KindSession, Title: s.Topic + "：" + s.Text, Where: title,
			Since: s.Active, Days: days(s.Active), Links: []Link{{Text: fmt.Sprintf("会话:%d", s.Line), URL: s.File}},
			NodeID: s.NodeID, File: s.File, Line: s.Line})
	}
	// 台账：每份只取最近 maxLedgerPerFile 行（台账按时间往下记，行号大的新）
	byFile := map[string][]LedgerLine{}
	var files []string
	for _, l := range in.Ledgers {
		if _, ok := byFile[l.Path]; !ok {
			files = append(files, l.Path)
		}
		byFile[l.Path] = append(byFile[l.Path], l)
	}
	sort.Strings(files)
	for _, f := range files {
		ls := byFile[f]
		sort.Slice(ls, func(i, j int) bool { return ls[i].Line > ls[j].Line })
		if len(ls) > maxLedgerPerFile {
			ls = ls[:maxLedgerPerFile]
		}
		for _, l := range ls {
			out = append(out, Candidate{Source: SrcLedger, Kind: KindLedger, Title: Trunc(l.Text, 160), Where: l.Topic,
				Since: l.Date, Days: days(l.Date), Decision: true, File: l.Path, Line: l.Line, Text: l.Text,
				Links: []Link{{Text: fmt.Sprintf("%s:%d", filepath.Base(l.Path), l.Line), URL: l.Path}}})
		}
	}
	for _, m := range in.Memory {
		url := m.File
		if in.MemDir != "" {
			url = filepath.Join(in.MemDir, m.File)
		}
		out = append(out, Candidate{Source: SrcMemory, Kind: KindMemory, Title: m.Title + "：" + m.Desc, Where: m.Title,
			Days: -1, Decision: true, Links: []Link{{Text: m.File, URL: url}}, File: m.File})
	}
	for i := range out {
		out[i].Key = fmt.Sprintf("c%d", i+1)
	}
	return out
}
