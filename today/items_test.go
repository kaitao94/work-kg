package today

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaitao94/work-kg/people"
	"github.com/kaitao94/work-kg/sessions"
	"github.com/kaitao94/work-kg/store"
)

// ---------- 天数 ----------

func TestDaysOpen_NaturalDaysShanghai(t *testing.T) {
	cases := []struct {
		opened, today string
		want          int
	}{
		{"2026-12-18", "2026-12-18", 0},
		{"2026-12-17", "2026-12-18", 1},
		{"2026-12-16", "2026-12-18", 2},
		{"2026-11-30", "2026-12-01", 1}, // 跨月
		{"2026-12-31", "2027-01-02", 2}, // 跨年
		{"2026-12-19", "2026-12-18", 0}, // 未来日期不算负数
		{"", "2026-12-18", 0},
	}
	for _, c := range cases {
		if got := DaysOpen(c.opened, c.today); got != c.want {
			t.Errorf("DaysOpen(%s, %s) = %d，want %d", c.opened, c.today, got, c.want)
		}
	}
	// 日期是上海日历日：上海 12-18 00:30（UTC 还是 12-17）与 12-17 23:30 差 1 天
	a := time.Date(2026, 12, 17, 23, 30, 0, 0, shanghaiTZ).Format(DateLayout)
	b := time.Date(2026, 12, 17, 16, 30, 0, 0, time.UTC).In(shanghaiTZ).Format(DateLayout)
	if got := DaysOpen(a, b); got != 1 {
		t.Errorf("上海 23:30 到次日 00:30 应算 1 天：%s → %s = %d", a, b, got)
	}
}

// ---------- 存取 ----------

func TestBook_AtomicSaveAndCorruptNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "items.json")
	bk, err := LoadBook(p)
	if err != nil || bk.Next != 1 || len(bk.Items) != 0 {
		t.Fatalf("文件不存在 = 空账本：%+v %v", bk, err)
	}
	bk.Items = append(bk.Items, &Item{ID: "it-0001", Title: "x", Status: StNew})
	bk.Next = 2
	if err := SaveBook(p, bk); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Errorf("原子写不应留下临时文件：%v", ents)
	}
	got, err := LoadBook(p)
	if err != nil || got.Next != 2 || got.Items[0].ID != "it-0001" {
		t.Fatalf("读回：%+v %v", got, err)
	}
	if err := os.WriteFile(p, []byte(`{"items": [`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBook(p); err == nil || !strings.Contains(err.Error(), "不覆盖") {
		t.Errorf("损坏的文件要报错：%v", err)
	}
}

// ---------- 强键 ----------

func TestSameTrace_StrongKeys(t *testing.T) {
	ledger := func(file string, line int, text string) *Trace {
		return &Trace{Source: SrcLedger, File: file, Line: line, Text: text}
	}
	chat := func(msg, conv, kind, title string) *Trace {
		return &Trace{Source: SrcChat, MsgKey: msg, ConvHash: conv, Kind: kind, Title: title}
	}
	l251 := "2026-12-17 8.18/8.19 本地文档改可用（飞书待同步）。第一批 blocked：等用户合 cronjob#24、ai-chat#60 并跑部署脚本。"
	cases := []struct {
		name string
		a, b *Trace
		want bool
	}{
		{"PR 同号", &Trace{Source: SrcPR, PR: "o/a#1"}, &Trace{Source: SrcPR, PR: "o/a#1"}, true},
		{"PR 不同号", &Trace{Source: SrcPR, PR: "o/a#1"}, &Trace{Source: SrcPR, PR: "o/a#2"}, false},
		{"台账行号漂移", ledger("/t.md", 251, l251), ledger("/t.md", 255, l251), true},
		{"台账措辞小改", ledger("/t.md", 251, l251), ledger("/t.md", 251, strings.Replace(l251, "（飞书待同步）", "（飞书待同步。）", 1)), true},
		{"台账别的行", ledger("/t.md", 251, l251), ledger("/t.md", 261, "2026-12-18 飞书开发文档已并入两批验收；待定：付费文章、卡包正式地址"), false},
		{"台账别的文件", ledger("/t.md", 251, l251), ledger("/u.md", 251, l251), false},
		{"聊天同节点", &Trace{Source: SrcChat, NodeID: "chat:x:1"}, &Trace{Source: SrcChat, NodeID: "chat:x:1"}, true},
		{"聊天同消息同类近似", chat("msg:oc:1", "", KindWaiting, "方瑶等我看 #779 评审"), chat("msg:oc:1", "", KindWaiting, "方瑶等我看 #779 的评审"), true},
		{"聊天同消息不同条（position 共用）", chat("msg:oc:1", "", KindWaiting, "方瑶等我看 #779 评审"), chat("msg:oc:1", "", KindWaiting, "王如明问社区范围怎么定"), false},
		{"聊天同消息不同类", chat("msg:oc:1", "", KindWaiting, "我确认卡包字段"), chat("msg:oc:1", "", KindTodo, "我确认卡包字段"), false},
		{"聊天同会话跨天", chat("", "h1", KindWaiting, "方瑶等我看 #779 评审"), chat("", "h1", KindWaiting, "方瑶等我看 #779 的评审"), true},
		{"会话同行", &Trace{Source: SrcSession, File: "/s.jsonl", Line: 3}, &Trace{Source: SrcSession, File: "/s.jsonl", Line: 3}, true},
		{"跨来源不算", &Trace{Source: SrcLedger, File: "/t.md", Text: "x"}, &Trace{Source: SrcMemory, File: "/t.md"}, false},
	}
	for _, c := range cases {
		if got := SameTrace(c.a, c.b); got != c.want {
			t.Errorf("%s：SameTrace = %v，want %v", c.name, got, c.want)
		}
	}
}

func TestCanonCtx_DisambiguatesByContext(t *testing.T) {
	r := NewRepoResolver([]people.Repo{
		{ID: "v5-cronjob", GitHub: "MyVitals/ihealth-myvitals50-cronjob"},
		{ID: "vela-cronjob", GitHub: "MyVitals/ihealth-vela-backend-cronjob"},
	}, nil)
	cases := map[string]string{
		"Vela接口协议 台账":                "myvitals/ihealth-vela-backend-cronjob",
		"5.0 ihealth-myvitals50 的提醒": "myvitals/ihealth-myvitals50-cronjob",
		"没有线索":                       "cronjob",
		"vela 与 myvitals50 都提到":      "cronjob", // 两边独有词都出现：不猜
	}
	for ctx, want := range cases {
		if got := r.CanonCtx("cronjob", ctx); got != want {
			t.Errorf("CanonCtx(cronjob, %q) = %q，want %q", ctx, got, want)
		}
	}
	if r.Canon("cronjob") != "cronjob" {
		t.Error("不带上下文的 Canon 仍不猜")
	}
	got := PRRefsCtx("等用户合 cronjob#24", "/dev-notes/Vela接口协议/台账.md", r)
	if fmt.Sprint(got) != "[myvitals/ihealth-vela-backend-cronjob#24]" {
		t.Errorf("台账路径带 Vela：%v", got)
	}
}

// ---------- 模型配对校验 ----------

func TestValidatePairs_OnlyRealIDs(t *testing.T) {
	in := MatchInput{
		Items: []MatchItem{{ID: "it-0001", Title: "卡包字段"}, {ID: "it-0002", Title: "合 #24", PRs: []string{"o/a#24"}}},
		Cands: []MatchCand{{Key: "c1"}, {Key: "c2"}, {Key: "c3", PRs: []string{"o/a#24", "o/b#60"}}, {Key: "c4"}},
	}
	pairs := []MatchPair{
		{Cand: "c1", Item: "it-0001"},  // ✓
		{Cand: "c1", Item: "it-0002"},  // 同一候选第二对：丢
		{Cand: "c2", Item: "it-9999"},  // 编造的事项：丢
		{Cand: "c9", Item: "it-0001"},  // 编造的候选：丢
		{Cand: "c4", Item: "c4"},       // 指向自己：丢
		{Cand: "c3", Item: "it-0002"},  // PR 组不同（不桥接）：丢
		{Cand: "c2", Item: "it-0002"},  // 没 PR 的挂到带 PR 的事项：✓（事项按痕迹了结才关）
		{Cand: "c4", Item: " c2 "},     // 新候选之间：✓（去空白）
		{Cand: "c2", Item: "it-0001 "}, // c2 第一条合法的：✓
	}
	got := ValidatePairs(pairs, in)
	if fmt.Sprint(got) != "[{c1 it-0001} {c2 it-0002} {c4 c2}]" {
		t.Errorf("ValidatePairs：%v", got)
	}
}

// ---------- 匹配 ----------

func ledgerCand(key, file string, line int, text, since string) Candidate {
	return Candidate{Key: key, Source: SrcLedger, Kind: KindLedger, Title: Trunc(text, 120), Text: text, File: file, Line: line,
		Since: since, Decision: true, Where: "台账", Links: []Link{{Text: fmt.Sprintf("台账.md:%d", line), URL: file}}}
}

func chatCand(key, conv, msg, kind, text string, who ...string) Candidate {
	c := Candidate{Key: key, Source: SrcChat, Kind: kind, Title: text, Who: who, ConvHash: conv, Since: "2026-12-18",
		Waiting: kind == KindWaiting, NodeID: "chat:2026-12-18:" + conv + ":" + key}
	if msg != "" {
		c.Links = []Link{{Text: "飞书", URL: "https://applink.feishu.cn/client/chat/open?openChatId=oc_1&position=" + msg}}
	}
	return c
}

func TestAssignItems_StrongThenModelThenText(t *testing.T) {
	r := testResolver()
	bk := &Book{Version: 1, Next: 3, Items: []*Item{
		{ID: "it-0001", Title: "等用户合 ai-chat#60", Status: StWaitMe, Opened: "2026-12-17",
			Traces: []*Trace{{Source: SrcLedger, File: "/t.md", Line: 251, Text: "等用户合 ihealth-vela-backend-ai-chat#60 并跑部署脚本"}},
			PRs:    []string{"myvitals/ihealth-vela-backend-ai-chat#60"}},
		{ID: "it-0002", Title: "确认 B 版卡包样例字段", Who: []string{"赵雨蕾"}, Status: StWaitMe, Opened: "2026-12-17",
			Traces: []*Trace{{Source: SrcLedger, File: "/t.md", Line: 259, Text: "卡包 card_list_full 样例字段未核"}}},
	}}
	cands := []Candidate{
		ledgerCand("c1", "/t.md", 253, "等用户合 ihealth-vela-backend-ai-chat#60 并跑部署脚本", "2026-12-17"), // 强键：同一行漂移
		chatCand("c2", "h9", "103", KindWaiting, "赵雨蕾等我确认 B 版卡包样例字段是否够用", "赵雨蕾"),                    // 模型 → it-0002
		chatCand("c3", "h8", "", KindTodo, "完全无关的一件新事"),                                             // 模型编了 id → 新建
	}
	var got MatchInput
	model := func(in MatchInput) ([]MatchPair, error) {
		got = in
		return []MatchPair{{Cand: "c2", Item: "it-0002"}, {Cand: "c3", Item: "it-0042"}}, nil
	}
	res := AssignItems(bk, cands, r, "2026-12-18", model)
	if res.ItemOf["c1"].ID != "it-0001" || res.ItemOf["c2"].ID != "it-0002" || res.ItemOf["c3"].ID != "it-0003" {
		t.Fatalf("挂接：c1→%s c2→%s c3→%s", res.ItemOf["c1"].ID, res.ItemOf["c2"].ID, res.ItemOf["c3"].ID)
	}
	if res.Stats.Strong != 1 || res.Stats.Model != 1 || res.Stats.New != 1 || bk.Next != 4 {
		t.Errorf("统计：%+v next=%d", res.Stats, bk.Next)
	}
	if len(got.Cands) != 2 || len(got.Items) != 2 {
		t.Errorf("模型只看强键没挂上的新候选 + 未关闭事项：%+v", got)
	}

	// 模型失败 → 文本相似兜底，同人优先
	bk2 := &Book{Version: 1, Next: 3, Items: []*Item{
		{ID: "it-0001", Title: "确认卡包样例字段是否够用", Who: []string{"王如明"}, Status: StWaitMe},
		{ID: "it-0002", Title: "确认卡包样例字段是否够用了", Who: []string{"赵雨蕾"}, Status: StWaitMe},
	}}
	fail := func(MatchInput) ([]MatchPair, error) { return nil, errors.New("网关 502") }
	res = AssignItems(bk2, []Candidate{chatCand("c1", "h1", "", KindWaiting, "确认卡包样例字段是否够用", "赵雨蕾")}, r, "2026-12-18", fail)
	if res.ItemOf["c1"].ID != "it-0002" || res.Stats.Text != 1 || !strings.Contains(res.Stats.ModelNote, "模型失败") {
		t.Errorf("文本兜底同人优先：%s %+v", res.ItemOf["c1"].ID, res.Stats)
	}
}

// 强键优先于模型：已完成事项不给模型看，只能靠同一条痕迹挂回去；模型给别的配对也不改强键结果。
func TestAssignItems_StrongKeyBeatsModelAndReachesDone(t *testing.T) {
	r := testResolver()
	text := "2026-12-17 待用户定：卡包正式地址用哪个域名"
	bk := &Book{Version: 1, Next: 3, Items: []*Item{
		{ID: "it-0001", Title: text, Status: StDone, Traces: []*Trace{{Source: SrcLedger, File: "/t.md", Line: 40, Text: text, Done: "台账 :40 已标完成"}}},
		{ID: "it-0002", Title: "卡包正式地址用哪个域名", Status: StWaitMe},
	}}
	c := ledgerCand("c1", "/t.md", 44, text+"。", "2026-12-17") // 行号漂移 + 措辞小改
	model := func(in MatchInput) ([]MatchPair, error) { return []MatchPair{{Cand: "c1", Item: "it-0002"}}, nil }
	res := AssignItems(bk, []Candidate{c}, r, "2026-12-18", model)
	if res.ItemOf["c1"].ID != "it-0001" || res.Stats.Strong != 1 || res.Stats.Model != 0 {
		t.Errorf("同一行台账应按强键挂回已完成的 it-0001：%s %+v", res.ItemOf["c1"].ID, res.Stats)
	}
}

func TestAssignItems_NoPRBridge(t *testing.T) {
	r := testResolver()
	bk := &Book{Version: 1, Next: 2, Items: []*Item{
		{ID: "it-0001", Title: "合 console#779", Status: StWaitElse, PRs: []string{"myvitals/ihealth-myvitals-console#779"},
			Traces: []*Trace{{Source: SrcPR, PR: "myvitals/ihealth-myvitals-console#779"}}},
	}}
	multi := chatCand("c1", "h1", "", KindTodo, "console#779 和 console#780 一起合")
	model := func(in MatchInput) ([]MatchPair, error) { return []MatchPair{{Cand: "c1", Item: "it-0001"}}, nil }
	res := AssignItems(bk, []Candidate{multi}, r, "2026-12-18", model)
	it := res.ItemOf["c1"]
	if it.ID != "it-0002" {
		t.Fatalf("提到两个 PR 的不挂到只对应一个 PR 的事项：%s", it.ID)
	}
	ApplyAssign(res, []Candidate{multi}, r, "2026-12-18")
	if fmt.Sprint(it.PRs) != "[myvitals/ihealth-myvitals-console#779 myvitals/ihealth-myvitals-console#780]" {
		t.Errorf("单独成事项并记下两个 PR：%v", it.PRs)
	}
	if PRCloseReason(it.PRs, map[string]string{"myvitals/ihealth-myvitals-console#779": PRMerged}) != "" {
		t.Error("只合了一个不关")
	}
	if PRCloseReason(it.PRs, map[string]string{"myvitals/ihealth-myvitals-console#779": PRMerged, "myvitals/ihealth-myvitals-console#780": PRClosed}) == "" {
		t.Error("全部合并 / 关闭才关")
	}
}

// ---------- 关闭 ----------

func TestPRCloseReason(t *testing.T) {
	prs := []string{"o/a#1", "o/b#2"}
	cases := []struct {
		states map[string]string
		want   bool
	}{
		{map[string]string{"o/a#1": PRMerged, "o/b#2": PRMerged}, true},
		{map[string]string{"o/a#1": PRMerged, "o/b#2": PRClosed}, true},
		{map[string]string{"o/a#1": PRMerged, "o/b#2": PROpen}, false},
		{map[string]string{"o/a#1": PRMerged}, false}, // 查失败 = 未知，不关
		{nil, false},
	}
	for i, c := range cases {
		if got := PRCloseReason(prs, c.states) != ""; got != c.want {
			t.Errorf("#%d %v：关=%v，want %v", i, c.states, got, c.want)
		}
	}
	if PRCloseReason(nil, nil) != "" {
		t.Error("没有 PR 不按 PR 关")
	}
}

func TestLedgerTraceDone(t *testing.T) {
	r := NewRepoResolver([]people.Repo{
		{ID: "v5-cronjob", GitHub: "MyVitals/ihealth-myvitals50-cronjob"},
		{ID: "vela-cronjob", GitHub: "MyVitals/ihealth-vela-backend-cronjob"},
		{ID: "v5-ai-chat", GitHub: "MyVitals/ihealth-myvtals50-ai-chat"},
		{ID: "vela-ai-chat", GitHub: "MyVitals/ihealth-vela-backend-ai-chat"},
	}, nil)
	l251 := "2026-12-17 8.18/8.19 本地文档改可用（飞书待同步）。第一批 blocked：等用户合 cronjob#24、ai-chat#60 并跑部署脚本。"
	l259 := "2026-12-18 第一批四项小改+card_id 上测试服：PR cronjob#24、ai-chat#60、#62 均合 develop。卡包 card_list_full 是否已上测试服、样例字段未核（等用户存附件）。"
	file := "/x/dev-notes/Vela接口协议/台账.md"
	tr := &Trace{Source: SrcLedger, File: file, Line: 2, Text: l251, Where: "Vela接口协议"}
	tr.PRs = PRRefsCtx(l251, file, r)
	if len(tr.PRs) != 2 {
		t.Fatalf("台账行的 PR 应按 Vela 上下文归一：%v", tr.PRs)
	}
	cases := []struct {
		name, content string
		done          bool
		why           string
	}{
		{"还开着", "# 台账\n- " + l251 + "\n- 2026-12-18 别的事\n", false, ""},
		{"标完成", "# 台账\n- ~~" + l251 + "~~\n", true, "已标完成"},
		{"被后文取代（均合）", "# 台账\n- " + l251 + "\n- 别的\n- " + l259 + "\n", true, "被台账 :4 取代"},
		{"后文同话题但没了结", "# 台账\n- " + l251 + "\n- 2026-12-18 第一批 cronjob#24 还在等评审\n", false, ""},
		{"行消失", "# 台账\n- 2026-12-18 别的事\n", true, "消失"},
		{"行号漂移仍找得到", "# 台账\n\n\n\n- " + l251 + "\n", false, ""},
	}
	for _, c := range cases {
		done, why := LedgerTraceDone(tr, c.content, r)
		if done != c.done || !strings.Contains(why, c.why) {
			t.Errorf("%s：done=%v why=%q", c.name, done, why)
		}
	}
}

// ---------- 状态 ----------

func TestNextStatus_AllTransitions(t *testing.T) {
	cases := []struct {
		name string
		in   StatusInput
		want string
		why  string // 期望原因片段；"" = 不应记历史
	}{
		{"新建", StatusInput{IsNew: true, WaitingMe: true}, StNew, "首次出现"},
		{"新建即了结", StatusInput{IsNew: true, CloseReason: "PR 全部合并"}, StDone, "首次出现时已了结"},
		{"新来的→等我", StatusInput{Cur: StNew, WaitingMe: true}, StWaitMe, "信号变化"},
		{"新来的→在做", StatusInput{Cur: StNew, Doing: true}, StDoing, "信号变化"},
		{"新来的→等别人", StatusInput{Cur: StNew, WaitingElse: true}, StWaitElse, "信号变化"},
		{"新来的无信号→在做", StatusInput{Cur: StNew}, StDoing, "信号变化"},
		{"首次出现当天重跑仍新来的", StatusInput{Cur: StNew, FirstDay: true, WaitingMe: true}, StNew, ""},
		{"首次出现当天重跑即了结", StatusInput{Cur: StNew, FirstDay: true, CloseReason: "x"}, StDone, "x"},
		{"新来的→已完成", StatusInput{Cur: StNew, CloseReason: "台账已标完成"}, StDone, "台账已标完成"},
		{"等我→在做", StatusInput{Cur: StWaitMe, Doing: true}, StDoing, "信号变化"},
		{"等我→等别人", StatusInput{Cur: StWaitMe, WaitingElse: true}, StWaitElse, "信号变化"},
		{"等我→已完成", StatusInput{Cur: StWaitMe, WaitingMe: true, CloseReason: "x"}, StDone, "x"},
		{"等我保持", StatusInput{Cur: StWaitMe, WaitingMe: true}, StWaitMe, ""},
		{"等我无信号保持", StatusInput{Cur: StWaitMe}, StWaitMe, ""},
		{"在做→等我（等我优先）", StatusInput{Cur: StDoing, Doing: true, WaitingMe: true}, StWaitMe, "信号变化"},
		{"在做→等别人", StatusInput{Cur: StDoing, WaitingElse: true}, StWaitElse, "信号变化"},
		{"在做→已完成", StatusInput{Cur: StDoing, CloseReason: "x"}, StDone, "x"},
		{"在做保持", StatusInput{Cur: StDoing, Doing: true, WaitingElse: true}, StDoing, ""},
		{"等别人→等我", StatusInput{Cur: StWaitElse, WaitingMe: true}, StWaitMe, "信号变化"},
		{"等别人→在做", StatusInput{Cur: StWaitElse, Doing: true}, StDoing, "信号变化"},
		{"等别人→已完成", StatusInput{Cur: StWaitElse, CloseReason: "x"}, StDone, "x"},
		{"等别人保持", StatusInput{Cur: StWaitElse, WaitingElse: true}, StWaitElse, ""},
		{"已完成保持", StatusInput{Cur: StDone, WaitingMe: true}, StDone, ""},
		{"已完成有新动静但仍满足关闭", StatusInput{Cur: StDone, NewActivity: "聊天：x", CloseReason: "x"}, StDone, ""},
		{"已完成→重新打开等我", StatusInput{Cur: StDone, NewActivity: "聊天：又来催", WaitingMe: true}, StWaitMe, "重新打开"},
		{"已完成→重新打开在做", StatusInput{Cur: StDone, NewActivity: "会话：x"}, StDoing, "重新打开"},
		{"已完成→重新打开等别人", StatusInput{Cur: StDone, NewActivity: "PR：x", WaitingElse: true}, StWaitElse, "重新打开"},
	}
	for _, c := range cases {
		got, why := NextStatus(c.in)
		if got != c.want || (c.why == "" && why != "") || (c.why != "" && !strings.Contains(why, c.why)) {
			t.Errorf("%s：%s %q，want %s %q", c.name, got, why, c.want, c.why)
		}
	}
}

// ---------- PR 状态 ----------

func TestGhPRState_BatchWithFailure(t *testing.T) {
	var calls []string
	var mu sync.Mutex
	inner := fakeRun(map[string]string{
		"gh pr view 24 -R MyVitals/ihealth-vela-backend-cronjob --json state,mergedAt,closedAt": `{"state":"MERGED","mergedAt":"2026-12-18T00:41:58Z","closedAt":"2026-12-18T00:41:58Z"}`,
		"gh pr view 7 -R o/open --json state,mergedAt,closedAt":                                 `{"state":"OPEN","mergedAt":null,"closedAt":null}`,
	}, map[string]error{
		"gh pr view 60 -R MyVitals/ihealth-vela-backend-ai-chat --json state,mergedAt,closedAt": errors.New("HTTP 502"),
	}, &calls)
	run := func(ctx context.Context, name string, args ...string) ([]byte, error) { // GhPRState 并发调，假实现要加锁
		mu.Lock()
		defer mu.Unlock()
		return inner(ctx, name, args...)
	}
	got := GhPRState{Run: run, Timeout: time.Second}.PRStates(context.Background(), []string{
		"MyVitals/ihealth-vela-backend-cronjob#24", "MyVitals/ihealth-vela-backend-ai-chat#60", "o/open#7", "ai-chat#3",
	})
	if got["MyVitals/ihealth-vela-backend-cronjob#24"].State != PRMerged || got["o/open#7"].State != PROpen {
		t.Errorf("状态：%+v", got)
	}
	if got["MyVitals/ihealth-vela-backend-ai-chat#60"].Err == "" || got["ai-chat#3"].Err == "" {
		t.Errorf("单个失败 / 仓名认不出只记错误：%+v", got)
	}
	if len(calls) != 3 {
		t.Errorf("认不出仓的不调 gh：%v", calls)
	}
}

// ---------- 图 ----------

func TestBuildItemGraph_TracksOnlyExisting(t *testing.T) {
	items := []*Item{{ID: "it-0001", Title: "卡包字段", Status: StWaitMe, Opened: "2026-12-17", Who: []string{"赵雨蕾", "路人"},
		Traces: []*Trace{{Source: SrcChat, NodeID: "chat:2026-12-18:h:0"}, {Source: SrcChat, NodeID: "chat:gone:0"}, {Source: SrcLedger, File: "/t.md", Line: 3}}}}
	personOf := func(n string) string {
		if n == "赵雨蕾" {
			return "zhaoyulei"
		}
		return ""
	}
	exists := func(id string) bool { return id == "chat:2026-12-18:h:0" || id == people.PPerson+"zhaoyulei" }
	nodes, edges := BuildItemGraph(items, "2026-12-18", personOf, exists)
	if len(nodes) != 1 || nodes[0].ID != "item:it-0001" || nodes[0].Kind != "item" || !strings.Contains(nodes[0].Text, "已挂 1 天") {
		t.Fatalf("节点：%+v", nodes)
	}
	if fmt.Sprint(edges) != fmt.Sprint([]store.Edge{
		{Src: "item:it-0001", Dst: people.PPerson + "zhaoyulei", Kind: "MENTIONS", Evidence: "it-0001"},
		{Src: "item:it-0001", Dst: "chat:2026-12-18:h:0", Kind: "TRACKS", Evidence: SrcChat},
	}) {
		t.Errorf("边：%+v", edges)
	}
}

// ---------- 端到端：Run 两天 ----------

type dayLedgers struct{ lines []LedgerLine }

func (d *dayLedgers) Ledgers(context.Context, time.Time) ([]LedgerLine, string, error) {
	return d.lines, "", nil
}

type fakePRState struct {
	states map[string]PRState
	asked  []string
}

func (f *fakePRState) PRStates(_ context.Context, keys []string) map[string]PRState {
	f.asked = append(f.asked, keys...)
	out := map[string]PRState{}
	for _, k := range keys {
		out[k] = f.states[k]
	}
	return out
}

type fakeGraph struct{ n int }

func (f *fakeGraph) WriteItems(_ context.Context, items []*Item, _ string, _ func(string) string) error {
	f.n = len(items)
	return nil
}

type fakeMatcher struct {
	pairs []MatchPair
	calls int
}

func (f *fakeMatcher) MatchItems(_ context.Context, in MatchInput, u *sessions.Usage) ([]MatchPair, error) {
	f.calls++
	return f.pairs, nil
}

const kitPR = "myvitals/ihealth-vela-backend-kit#5"

func TestRun_ItemsAcrossTwoDays(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "台账.md")
	lPR := "2026-12-17 第一批 blocked：等用户合 ihealth-vela-backend-kit#5 并跑部署脚本"
	lAB := "2026-12-17 待用户定：卡包选 A 还是 B"
	files := map[string]string{ledgerPath: "# 台账\n- " + lPR + "\n- " + lAB + "\n"}
	ledgers := &dayLedgers{lines: []LedgerLine{
		{Path: ledgerPath, Line: 2, Topic: "某功能", Text: lPR, Date: "2026-12-17"},
		{Path: ledgerPath, Line: 3, Topic: "某功能", Text: lAB, Date: "2026-12-17"},
	}}
	chats := &fakeChats{items: []ChatItem{
		{ID: "chat:2026-12-16:h1:0", Date: "2026-12-16", ConvHash: "h1", Conv: "赵雨蕾", ConvKind: "飞书单聊", Kind: "waiting", Text: "赵雨蕾等我确认卡包样例字段", People: []string{"赵雨蕾"}},
	}}
	prs := &fakePRState{states: map[string]PRState{kitPR: {State: PROpen}}}
	graph := &fakeGraph{}
	tracker := &ItemTracker{Path: filepath.Join(dir, "items.json"), PRState: prs, Graph: graph,
		ReadFile: func(p string) ([]byte, error) {
			if s, ok := files[p]; ok {
				return []byte(s), nil
			}
			return nil, fs.ErrNotExist
		}}
	run := func(date string) (*Result, JSONReport) {
		t.Helper()
		r := &Runner{People: mustPeople(t), Chats: chats, Ledgers: ledgers, Loc: sh, ReportDir: filepath.Join(dir, "reports"), Items: tracker}
		res, err := r.Run(context.Background(), date)
		if err != nil {
			t.Fatal(err)
		}
		var jr JSONReport
		if err := json.Unmarshal(res.JSON, &jr); err != nil {
			t.Fatal(err)
		}
		return res, jr
	}
	find := func(jr JSONReport, sub string) *JSONItem {
		for i := range jr.Items {
			if strings.Contains(jr.Items[i].Title, sub) {
				return &jr.Items[i]
			}
		}
		return nil
	}

	// 第 1 天：三件新事项
	res1, jr1 := run("2026-12-17")
	chat1 := find(jr1, "卡包样例字段")
	if chat1 == nil || chat1.ItemID == "" || chat1.Status != StNew || chat1.Opened != "2026-12-16" || chat1.DaysOpen == nil || *chat1.DaysOpen != 1 {
		t.Fatalf("第 1 天聊天条目要带事项编号 / 新来的 / 首次出现 / 已挂天数：%+v", chat1)
	}
	if !strings.Contains(res1.Markdown, chat1.ItemID+"（新来的，自 "+shortDate(chat1.Opened)+" 已挂 1 天）") {
		t.Errorf("md 要写「已挂 N 天」：\n%s", res1.Markdown)
	}
	if graph.n != 3 {
		t.Errorf("事项整体写图：%d", graph.n)
	}
	// 同一天重跑：编号不变、仍是新来的
	if _, jr := run("2026-12-17"); find(jr, "卡包样例字段").ItemID != chat1.ItemID || find(jr, "卡包样例字段").Status != StNew {
		t.Errorf("同一天重跑：%+v", find(jr, "卡包样例字段"))
	}

	// 第 2 天：聊天换了措辞（同一会话），PR 合了，台账 A/B 那行被后文取代
	chats.items = []ChatItem{
		{ID: "chat:2026-12-18:h1:0", Date: "2026-12-18", ConvHash: "h1", Conv: "赵雨蕾", ConvKind: "飞书单聊", Kind: "waiting", Text: "赵雨蕾等我确认卡包样例的字段", People: []string{"赵雨蕾"}},
	}
	files[ledgerPath] = "# 台账\n- " + lPR + "\n- " + lAB + "\n- 2026-12-18 卡包选 A 还是 B：已定 B ✅\n"
	prs.states[kitPR] = PRState{State: PRMerged}
	res2, jr2 := run("2026-12-18")
	chat2 := find(jr2, "卡包样例的字段")
	if chat2 == nil || chat2.ItemID != chat1.ItemID || *chat2.DaysOpen != 2 || chat2.Status != StWaitMe {
		t.Fatalf("第 2 天同一件事编号不变、已挂 +1、状态等我：%+v", chat2)
	}
	if jr2.Summary.Counts[SecClosed] != 2 {
		t.Errorf("昨天关掉的：%v", jr2.Summary.Counts)
	}
	if _, jr := run("2026-12-18"); jr.Summary.Counts[SecClosed] != 2 {
		t.Errorf("同一天重跑，当天关掉的仍列全：%v", jr.Summary.Counts)
	}
	for _, it := range jr2.Items {
		if strings.Contains(it.Title, "kit#5") || strings.Contains(it.Title, "选 A 还是 B") {
			if it.Section != SecClosed || it.Status != StDone {
				t.Errorf("已完成的只进「昨天关掉的」，不进待办：%+v", it)
			}
		}
	}
	md := res2.Markdown
	if !strings.Contains(md, "## 7. 昨天关掉的") || !strings.Contains(md, "PR 全部合并 / 关闭：ihealth-vela-backend-kit#5 已合并") || !strings.Contains(md, "被台账 :4 取代") {
		t.Errorf("关闭原因：\n%s", md)
	}
	bk, err := LoadBook(tracker.Path)
	if err != nil {
		t.Fatal(err)
	}
	var kit *Item
	for _, it := range bk.Items {
		if containsStr(it.PRs, kitPR) {
			kit = it
		}
	}
	if kit == nil || kit.Status != StDone || kit.ClosedOn != "2026-12-18" || len(kit.History) != 2 || kit.History[1].To != StDone {
		t.Fatalf("PR 事项关闭与历史：%+v", kit)
	}

	// 第 3 天：已完成的 PR 事项又有人在聊天里提（新动静）→ 重新打开
	chats.items = append(chats.items, ChatItem{ID: "chat:2026-12-19:h2:0", Date: "2026-12-19", ConvHash: "h2", Conv: "方瑶", ConvKind: "飞书单聊",
		Kind: "waiting", Text: "方瑶等我看 ihealth-vela-backend-kit#5 合进去后的报错", People: []string{"方瑶"}})
	_, jr3 := run("2026-12-19")
	re := find(jr3, "合进去后的报错")
	if re == nil || re.ItemID != kit.ID || re.Status != StWaitMe {
		t.Fatalf("已完成事项有新动静要重新打开：%+v", re)
	}
	bk, _ = LoadBook(tracker.Path)
	for _, it := range bk.Items {
		if it.ID == kit.ID {
			last := it.History[len(it.History)-1]
			if last.From != StDone || !strings.Contains(last.Reason, "重新打开") || it.ClosedOn != "" {
				t.Errorf("重新打开要进历史并清关闭日期：%+v", it)
			}
		}
	}
}

func TestRun_ItemsCorruptBookKeepsReport(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "items.json")
	if err := os.WriteFile(p, []byte("{坏"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &Runner{People: mustPeople(t), Chats: &fakeChats{items: flowChats()}, Loc: sh, ReportDir: dir, Items: &ItemTracker{Path: p}}
	res, err := r.Run(context.Background(), "2026-12-18")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Markdown, "方瑶等我看 #779") || !strings.Contains(res.Markdown, "损坏") {
		t.Errorf("账本损坏：清单照出、事项状态报错：\n%s", res.Markdown)
	}
	if b, _ := os.ReadFile(p); string(b) != "{坏" {
		t.Errorf("损坏的 items.json 不许被覆盖：%q", b)
	}
}

func TestRun_ItemsDryWritesNothing(t *testing.T) {
	dir := t.TempDir()
	m := &fakeMatcher{}
	g := &fakeGraph{}
	r := &Runner{People: mustPeople(t), Chats: &fakeChats{items: flowChats()}, Loc: sh, Dry: true,
		Items: &ItemTracker{Path: filepath.Join(dir, "items.json"), Matcher: m, Graph: g}}
	res, err := r.Run(context.Background(), "2026-12-18")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "items.json")); !errors.Is(err, fs.ErrNotExist) || g.n != 0 || m.calls != 0 {
		t.Errorf("-dry 不写 items.json、不写图、不调模型：%v %d %d", err, g.n, m.calls)
	}
	if !strings.Contains(res.Markdown, "it-0001（新来的") {
		t.Errorf("-dry 仍在清单里显示事项：\n%s", res.Markdown)
	}
}
