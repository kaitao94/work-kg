package today

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---------- 1. 任一事项的 PR 组只来自一组相容的 PR ----------

func TestAssignItems_ChainAndFanInDoNotBridgePRs(t *testing.T) {
	r := testResolver()
	const pr779 = "myvitals/ihealth-myvitals-console#779"
	t.Run("链式 c1(780)→c2(无 PR)→it-0001(779)", func(t *testing.T) {
		bk := &Book{Version: 1, Next: 2, Items: []*Item{
			{ID: "it-0001", Title: "合 console#779", Status: StWaitElse, PRs: []string{pr779}, Traces: []*Trace{{Source: SrcPR, PR: pr779}}},
		}}
		c1 := chatCand("c1", "h1", "", KindTodo, "console#780 要补测试")
		c2 := chatCand("c2", "h2", "", KindTodo, "补测试这件事")
		model := func(MatchInput) ([]MatchPair, error) {
			return []MatchPair{{Cand: "c1", Item: "c2"}, {Cand: "c2", Item: "it-0001"}}, nil
		}
		cands := []Candidate{c1, c2}
		res := AssignItems(bk, cands, r, "2026-12-18", model)
		ApplyAssign(res, cands, r, "2026-12-18")
		if res.ItemOf["c1"].ID == "it-0001" || res.ItemOf["c2"].ID == "it-0001" {
			t.Errorf("780 经 c2 被桥进 779 的事项：c1→%s c2→%s", res.ItemOf["c1"].ID, res.ItemOf["c2"].ID)
		}
		if res.ItemOf["c1"] != res.ItemOf["c2"] {
			t.Errorf("c1、c2 这对本身相容，应同一件：%s %s", res.ItemOf["c1"].ID, res.ItemOf["c2"].ID)
		}
		if got := bk.Items[0].PRs; len(got) != 1 || got[0] != pr779 {
			t.Errorf("it-0001 的 PR 组被污染：%v", got)
		}
	})
	t.Run("扇入 c1(780)、c2(781)→无 PR 的 it-0001", func(t *testing.T) {
		bk := &Book{Version: 1, Next: 2, Items: []*Item{
			{ID: "it-0001", Title: "console 发版", Status: StWaitMe, Traces: []*Trace{{Source: SrcLedger, File: "/t.md", Line: 3, Text: "待用户定 console 发版"}}},
		}}
		c1 := chatCand("c1", "h1", "", KindTodo, "console#780 要合")
		c2 := chatCand("c2", "h2", "", KindTodo, "console#781 要合")
		model := func(MatchInput) ([]MatchPair, error) {
			return []MatchPair{{Cand: "c1", Item: "it-0001"}, {Cand: "c2", Item: "it-0001"}}, nil
		}
		cands := []Candidate{c1, c2}
		res := AssignItems(bk, cands, r, "2026-12-18", model)
		ApplyAssign(res, cands, r, "2026-12-18")
		if res.ItemOf["c1"].ID != "it-0001" || res.ItemOf["c2"].ID == "it-0001" {
			t.Errorf("先到的 c1 挂上，c2 的 781 与已累积的 780 不相容应另起：c1→%s c2→%s", res.ItemOf["c1"].ID, res.ItemOf["c2"].ID)
		}
		if got := bk.Items[0].PRs; len(got) != 1 || !strings.HasSuffix(got[0], "#780") {
			t.Errorf("it-0001 的 PR 组应只有 780：%v", got)
		}
	})
}

// 强键把同一痕迹的两条候选并成一个新建节点时，节点的 PR 组要累积；否则模型再把带别的 PR 的候选配过来会桥接。
func TestAssignItems_StrongFreshNodeAccumulatesPRs(t *testing.T) {
	r := testResolver()
	c1 := ledgerCand("c1", "/t.md", 3, "待用户定 console 发版", "2026-12-17")
	part := ledgerCand("p", "/t.md", 3, "待用户定 console 发版", "2026-12-17")
	chat := chatCand("p2", "h1", "", KindTodo, "console#780 要合")
	c2 := chatCand("c2", "h1", "", KindTodo, "console#780 要合")
	c2.Parts = []Candidate{part, chat}
	c3 := chatCand("c3", "h3", "", KindTodo, "console#781 要合")
	model := func(in MatchInput) ([]MatchPair, error) { return []MatchPair{{Cand: "c3", Item: "new1"}}, nil }
	res := AssignItems(&Book{Version: 1, Next: 1}, []Candidate{c1, c2, c3}, r, "2026-12-18", model)
	if res.ItemOf["c1"] != res.ItemOf["c2"] {
		t.Fatalf("c2 含与 c1 同一条台账行，强键应同一件")
	}
	if res.ItemOf["c3"] == res.ItemOf["c1"] {
		t.Errorf("781 被配进已累积 780 的新建事项（桥接）")
	}
}

// ---------- 3. 一条痕迹只挂在一件事项上 ----------

// 别件里标了「并入」的旧痕迹不再作强键命中：否则候选会挂到已因并入关闭的事项上、被当成已完成藏起来。
func TestAssignItems_MergedAwayTraceIsNotAStrongHit(t *testing.T) {
	r := testResolver()
	bk := &Book{Version: 1, Next: 3, Items: []*Item{
		{ID: "it-0001", Title: "别的事", Status: StDoing, Traces: []*Trace{{Source: SrcChat, NodeID: "chat:y"}}},
		{ID: "it-0002", Title: "X 方案", Status: StDone, Traces: []*Trace{{Source: SrcLedger, File: "/t.md", Line: 9, Text: "待用户定 X 的方案", Done: "并入 it-0001"}}},
	}}
	c := ledgerCand("c1", "/t.md", 9, "待用户定 X 的方案", "2026-12-17")
	res := AssignItems(bk, []Candidate{c}, r, "2026-12-18", nil)
	if got := res.ItemOf["c1"].ID; got == "it-0002" {
		t.Errorf("挂到了已并入关闭的 it-0002")
	}
}

func TestTrack_StrongMultiHitMergesIntoSmallestID(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "items.json")
	chatTr := &Trace{Source: SrcChat, NodeID: "chat:x", Kind: KindTodo, Title: "做 X", First: "2026-12-17"}
	ledTr := &Trace{Source: SrcLedger, File: "/t.md", Line: 9, Text: "待用户定 X 的方案", First: "2026-12-17"}
	hist := []StatusChange{{Date: "2026-12-17", To: StNew, Reason: "首次出现"}}
	bk := &Book{Version: 1, Next: 3, Items: []*Item{
		{ID: "it-0002", Title: "X 方案", Status: StWaitMe, Opened: "2026-12-17", History: hist, Traces: []*Trace{ledTr}},
		{ID: "it-0001", Title: "做 X", Status: StDoing, Opened: "2026-12-17", History: hist, Traces: []*Trace{chatTr}},
	}}
	if err := SaveBook(p, bk); err != nil {
		t.Fatal(err)
	}
	p1 := chatCand("c1", "h1", "", KindTodo, "做 X")
	p1.NodeID = "chat:x"
	p2 := ledgerCand("c2", "/t.md", 9, "待用户定 X 的方案", "2026-12-17")
	merged := p1
	merged.Parts = []Candidate{p1, p2}
	tk := &ItemTracker{Path: p, ReadFile: func(string) ([]byte, error) { return []byte("- 待用户定 X 的方案\n"), nil }}
	for round := 1; round <= 2; round++ { // 同一天重跑：不再并入、不重复挂
		out, err := tk.Track(context.Background(), "2026-12-18", []Candidate{merged}, testResolver(), nil, TrackEnv{})
		if err != nil {
			t.Fatal(err)
		}
		if err := SaveBook(p, out.Book); err != nil {
			t.Fatal(err)
		}
		byID := map[string]*Item{}
		for _, it := range out.Book.Items {
			byID[it.ID] = it
		}
		one, two := byID["it-0001"], byID["it-0002"]
		if out.ItemOf["c1"] != one {
			t.Fatalf("第 %d 轮：命中两件应挂到编号最小的 it-0001，实际 %s", round, out.ItemOf["c1"].ID)
		}
		if len(one.Traces) != 2 || len(two.Traces) != 1 {
			t.Errorf("第 %d 轮：it-0001 应有聊天 + 台账两条，it-0002 留原痕迹：%d %d", round, len(one.Traces), len(two.Traces))
		}
		if two.Traces[0].Done != "并入 it-0001" || two.Status != StDone || !strings.Contains(two.CloseReason, "并入 it-0001") {
			t.Errorf("第 %d 轮：it-0002 的同一痕迹标并入并因此关闭：%q %s %q", round, two.Traces[0].Done, two.Status, two.CloseReason)
		}
		if one.Status == StDone {
			t.Errorf("第 %d 轮：it-0001 还开着", round)
		}
		if len(out.Book.Items) != 2 {
			t.Errorf("第 %d 轮：不该新建事项：%d", round, len(out.Book.Items))
		}
	}
}

func TestApplyAssign_SkipsTraceHeldByAnotherItem(t *testing.T) {
	r := testResolver()
	held := &Trace{Source: SrcLedger, File: "/t.md", Line: 9, Text: "待用户定 X 的方案"}
	merged := &Trace{Source: SrcLedger, File: "/t.md", Line: 9, Text: "待用户定 X 的方案", Done: "并入 it-0009"}
	one := &Item{ID: "it-0001", Status: StDoing}
	bk := &Book{Items: []*Item{one, {ID: "it-0002", Status: StWaitMe, Traces: []*Trace{held}}}}
	c := ledgerCand("c1", "/t.md", 9, "待用户定 X 的方案", "2026-12-17")
	res := AssignResult{ItemOf: map[string]*Item{"c1": one}, book: bk}
	if _, _, skipped := ApplyAssign(res, []Candidate{c}, r, "2026-12-18"); skipped != 1 || len(one.Traces) != 0 {
		t.Errorf("已挂在 it-0002 的痕迹不该再挂到 it-0001：skipped=%d traces=%d", skipped, len(one.Traces))
	}
	bk.Items[1].Traces = []*Trace{merged} // 别件里标了「并入」的不算挂着
	if _, _, skipped := ApplyAssign(res, []Candidate{c}, r, "2026-12-18"); skipped != 0 || len(one.Traces) != 1 {
		t.Errorf("别件里已并入的可以挂：skipped=%d traces=%d", skipped, len(one.Traces))
	}
}

// ---------- 2. 聊天痕迹了结 ⇔ 同会话有晚于 First 的相关结论 / 决策 ----------

func TestChatTraceDone(t *testing.T) {
	r := testResolver()
	tr := &Trace{Source: SrcChat, Kind: KindWaiting, Title: "赵雨蕾等我确认卡包样例字段", ConvHash: "h1", First: "2026-12-10",
		PRs: []string{"myvitals/ihealth-myvitals-console#780"}}
	ci := func(date, conv, kind, text string) ChatItem {
		return ChatItem{Date: date, ConvHash: conv, Kind: kind, Text: text}
	}
	cases := []struct {
		name  string
		later []ChatItem
		want  string
	}{
		{"同会话 12-15 相关结论", []ChatItem{ci("2026-12-15", "h1", "conclusion", "卡包样例字段已确认，按 B 版")}, "同会话后来有结论"},
		{"同会话决策提到同一个 PR", []ChatItem{ci("2026-12-15", "h1", "decision", "console#780 先合")}, "同会话后来有结论"},
		{"同会话不相关的结论不算", []ChatItem{ci("2026-12-15", "h1", "conclusion", "周五团建定在海底捞")}, ""},
		{"别的会话不算", []ChatItem{ci("2026-12-15", "h2", "conclusion", "卡包样例字段已确认，按 B 版")}, ""},
		{"同一天不算（抽取时已看过）", []ChatItem{ci("2026-12-10", "h1", "conclusion", "卡包样例字段已确认，按 B 版")}, ""},
		{"后续是等待 / 待办不算", []ChatItem{ci("2026-12-15", "h1", "waiting", "卡包样例字段还要再确认")}, ""},
	}
	for _, c := range cases {
		got := TraceDone(tr, nil, TraceLookups{Chat: func(string, string) ([]ChatItem, error) { return c.later, nil }}, r)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s：%q，want %q", c.name, got, c.want)
		}
	}
	if got := TraceDone(tr, nil, TraceLookups{Chat: func(string, string) ([]ChatItem, error) { return nil, errors.New("图打不开") }}, r); got != "" {
		t.Errorf("查不了不据此了结：%q", got)
	}
}

// ---------- 4. 记忆在途消失 → 了结；读失败不关 ----------

func TestTraceDone_Memory(t *testing.T) {
	tr := &Trace{Source: SrcMemory, File: "sse.md"}
	mem := func(in, known bool) TraceLookups {
		return TraceLookups{Memory: func(string) (bool, bool) { return in, known }}
	}
	if got := TraceDone(tr, nil, mem(false, true), testResolver()); !strings.Contains(got, "记忆已不在在途") {
		t.Errorf("读成功且不在在途 → 了结：%q", got)
	}
	if got := TraceDone(tr, nil, mem(true, true), testResolver()); got != "" {
		t.Errorf("还在在途 → 开着：%q", got)
	}
	if got := TraceDone(tr, nil, mem(false, false), testResolver()); got != "" {
		t.Errorf("读失败 → 不关：%q", got)
	}
}

// dayChats 按日期过滤（真实 GraphChats 也只回 from~to 的条目）。
type dayChats struct{ items []ChatItem }

func (d *dayChats) ChatItems(_ context.Context, from, to string) ([]ChatItem, error) {
	var out []ChatItem
	for _, it := range d.items {
		if it.Date >= from && it.Date <= to {
			out = append(out, it)
		}
	}
	return out, nil
}

type dayMemory struct {
	lines []MemoryLine
	err   error
}

func (d *dayMemory) Memory(context.Context) ([]MemoryLine, string, error) {
	return d.lines, "/mem", d.err
}

// 走 Runner 的调用点：聊天结论在 3 天窗口外、记忆在途行消失，第二次跑时两件都关；记忆读失败时不关。
func TestRun_ItemsCloseByLaterChatAndMemoryGone(t *testing.T) {
	for _, memFails := range []bool{false, true} {
		dir := t.TempDir()
		chats := &dayChats{items: []ChatItem{
			{ID: "chat:2026-12-10:h1:0", Date: "2026-12-10", ConvHash: "h1", Conv: "赵雨蕾", ConvKind: "飞书单聊", Kind: "waiting", Text: "赵雨蕾等我确认卡包样例字段", People: []string{"赵雨蕾"}},
		}}
		mem := &dayMemory{lines: []MemoryLine{{Title: "SSE脱敏", File: "sse.md", Desc: "待落码"}}}
		tracker := &ItemTracker{Path: filepath.Join(dir, "items.json")}
		run := func(date string) *Result {
			t.Helper()
			r := &Runner{People: mustPeople(t), Chats: chats, Memory: mem, Loc: sh, ReportDir: filepath.Join(dir, "reports"), Items: tracker}
			res, err := r.Run(context.Background(), date)
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		run("2026-12-10")
		bk, err := LoadBook(tracker.Path)
		if err != nil || len(bk.Items) != 2 {
			t.Fatalf("第 1 天应有聊天、记忆两件：%v %+v", err, bk)
		}
		// 12-13 同会话有了结论（12-18 的清单窗口是 12-15 起，抽取时的 FollowUp 看不到它）；记忆在途里 sse.md 没了
		chats.items = append(chats.items, ChatItem{ID: "chat:2026-12-13:h1:0", Date: "2026-12-13", ConvHash: "h1", Conv: "赵雨蕾", ConvKind: "飞书单聊",
			Kind: "conclusion", Text: "卡包样例字段已确认，按 B 版"})
		mem.lines = nil
		if memFails {
			mem.err = errors.New("MEMORY.md 读不了")
		}
		run("2026-12-18")
		bk, err = LoadBook(tracker.Path)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range bk.Items {
			src := it.Traces[0].Source
			wantDone := src == SrcChat || (src == SrcMemory && !memFails)
			if (it.Status == StDone) != wantDone {
				t.Errorf("记忆读失败=%v，%s 痕迹的事项 %s：状态 %s 原因 %q", memFails, src, it.ID, it.Status, it.CloseReason)
			}
		}
	}
}

// ---------- 5. 传入日期早于 LastRun：只算不写 ----------

func TestRun_ItemsOlderDateComputesButDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	chats := &dayChats{items: []ChatItem{
		{ID: "chat:2026-12-17:h1:0", Date: "2026-12-17", ConvHash: "h1", Conv: "赵雨蕾", ConvKind: "飞书单聊", Kind: "waiting", Text: "赵雨蕾等我确认卡包样例字段", People: []string{"赵雨蕾"}},
		{ID: "chat:2026-12-16:h2:0", Date: "2026-12-16", ConvHash: "h2", Conv: "方瑶", ConvKind: "飞书单聊", Kind: "waiting", Text: "方瑶等我看 console#779 评审", People: []string{"方瑶"}},
	}}
	tracker := &ItemTracker{Path: filepath.Join(dir, "items.json")}
	run := func(date string) *Result {
		t.Helper()
		r := &Runner{People: mustPeople(t), Chats: chats, Loc: sh, ReportDir: filepath.Join(dir, "reports"), Items: tracker}
		res, err := r.Run(context.Background(), date)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	run("2026-12-17")
	before, _ := os.ReadFile(tracker.Path)
	var bk Book
	if err := json.Unmarshal(before, &bk); err != nil || bk.LastRun != "2026-12-17" {
		t.Fatalf("写盘要记 LastRun：%v %q", err, bk.LastRun)
	}
	res := run("2026-12-16") // 补跑更早一天：照出清单，不动账本
	after, _ := os.ReadFile(tracker.Path)
	if string(after) != string(before) {
		t.Errorf("早于 LastRun 的日期不许写 items.json")
	}
	if !strings.Contains(res.Markdown, "早于上次运行 2026-12-17，只算不写") {
		t.Errorf("数据源状态要提示只算不写：\n%s", res.Markdown)
	}
	if !strings.Contains(res.Markdown, "方瑶等我看 console#779 评审") {
		t.Errorf("清单照出")
	}
	run("2026-12-17") // 同一天重跑照常写
	if b, _ := os.ReadFile(tracker.Path); !strings.Contains(string(b), `"last_run": "2026-12-17"`) {
		t.Errorf("同一天重跑照常写：\n%s", b)
	}
}

// ---------- 6. Track→Save 持 items.json.lock ----------

func TestRun_ItemsLockHeldSkipsItemsButKeepsReport(t *testing.T) {
	dir := t.TempDir()
	chats := &dayChats{items: []ChatItem{
		{ID: "chat:2026-12-18:h1:0", Date: "2026-12-18", ConvHash: "h1", Conv: "赵雨蕾", ConvKind: "飞书单聊", Kind: "waiting", Text: "赵雨蕾等我确认卡包样例字段", People: []string{"赵雨蕾"}},
	}}
	tracker := &ItemTracker{Path: filepath.Join(dir, "items.json"), LockWait: 300 * time.Millisecond}
	other := &ItemTracker{Path: tracker.Path}
	unlock, err := other.Lock(context.Background()) // 另一个 kg today 正在写
	if err != nil {
		t.Fatal(err)
	}
	r := &Runner{People: mustPeople(t), Chats: chats, Loc: sh, ReportDir: filepath.Join(dir, "reports"), Items: tracker}
	res, err := r.Run(context.Background(), "2026-12-18")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Markdown, "被另一个 kg today 占用") || !strings.Contains(res.Markdown, "卡包样例字段") {
		t.Errorf("拿不到锁：事项这一步报错、清单照出：\n%s", res.Markdown)
	}
	if _, err := os.Stat(tracker.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("拿不到锁不许写 items.json：%v", err)
	}
	unlock()
	if _, err := r.Run(context.Background(), "2026-12-18"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tracker.Path); err != nil {
		t.Errorf("锁释放后照常写：%v", err)
	}
}

// ---------- 7. 编号不变式：Next > 最大编号；重复 id 报损坏 ----------

func TestLoadBook_NextAndDuplicateIDs(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "items.json")
	write := func(s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"version":1,"next":1,"items":[{"id":"it-0001","title":"旧事"},{"id":"it-0007","title":"另一件"}]}`)
	bk, err := LoadBook(p)
	if err != nil || bk.Next != 8 {
		t.Fatalf("next 缺失 / 偏小要抬到最大编号 +1：%v %d", err, bk.Next)
	}
	res := AssignItems(bk, []Candidate{chatCand("c1", "h1", "", KindTodo, "完全不同的新事情")}, testResolver(), "2026-12-18", nil)
	if got := res.ItemOf["c1"].ID; got != "it-0008" {
		t.Errorf("新编号不得与已有重复：%s", got)
	}
	write(`{"version":1,"next":20,"items":[{"id":"it-0001"}]}`)
	if bk, _ := LoadBook(p); bk.Next != 20 {
		t.Errorf("next 本来够大就不动：%d", bk.Next)
	}
	write(`{"version":1,"next":3,"items":[{"id":"it-0001"},{"id":"it-0002"},{"id":"it-0001"}]}`)
	if _, err := LoadBook(p); err == nil || !strings.Contains(err.Error(), "it-0001 重复") {
		t.Errorf("重复编号报损坏：%v", err)
	}
}
