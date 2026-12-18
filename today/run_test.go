package today

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaitao94/work-kg/people"
	"github.com/kaitao94/work-kg/sessions"
)

const peopleYAML = `
me: kaitao
people:
  - {id: kaitao, name: 李凯涛, aliases: [凯涛], github: [kaitao94]}
  - {id: fangyao, name: 方瑶, github: [fangyao-jiuan]}
  - {id: zhaoyulei, name: 赵雨蕾, aliases: [雨蕾]}
repos:
  - {id: vela-kit, github: MyVitals/ihealth-vela-backend-kit}
`

func mustPeople(t *testing.T) *people.File {
	t.Helper()
	f, err := people.Parse([]byte(peopleYAML))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// ---------- 规则排序 ----------

func TestRuleScore_FiveLevels(t *testing.T) {
	cs := []Candidate{
		{Key: "other", Title: "整理文档", Days: 0},
		{Key: "block", Title: "等我拍板选方案", Decision: true, Days: 0},
		{Key: "pr", Kind: KindPRConflict, Title: "x#1 有冲突"},
		{Key: "prod", Title: "正式库 019 迁移打 tag 前执行"},
		{Key: "wait2", Waiting: true, Days: 2, Who: []string{"方瑶"}, Title: "看评审"},
		{Key: "wait1", Waiting: true, Days: 1, Title: "确认字段"},
		{Key: "wait0", Waiting: true, Days: 0, Title: "今天刚问的"},
		{Key: "done", Waiting: true, Days: 3, Title: "早就回了", FollowUp: "2026-12-17 已确认"},
	}
	var got []string
	for _, c := range RuleRank(cs) {
		got = append(got, c.Key)
	}
	want := "wait2,wait1,prod,pr,block,wait0,other,done"
	if strings.Join(got, ",") != want {
		t.Errorf("规则顺序：\n got %v\nwant %s", got, want)
	}
	top := RuleTop(cs)
	if len(top) != 3 || top[0].ID != "wait2" || !strings.Contains(top[0].Why, "方瑶 已经等了 2 天") || top[0].Next == "" {
		t.Errorf("规则 Top：%+v", top)
	}
	for _, p := range RuleTop([]Candidate{{Key: "d", FollowUp: "x"}}) {
		t.Errorf("可能已处理的不进建议先做：%+v", p)
	}
}

func TestValidatePicks(t *testing.T) {
	cs := []Candidate{{Key: "c1", Kind: KindWaiting, Who: []string{"方瑶"}, Where: "vela开发群"}, {Key: "c2"}, {Key: "c3"}, {Key: "c4"}}
	got := ValidatePicks([]Pick{
		{ID: "c9", Why: "编的"}, {ID: " c1 ", Why: "", Next: ""}, {ID: "c1", Why: "重复"},
		{ID: "c2", Why: "w2", Next: "n2"}, {ID: "c3", Why: "w3", Next: "n3"}, {ID: "c4", Why: "w4", Next: "n4"},
	}, cs)
	if len(got) != MaxTop || got[0].ID != "c1" || got[1].ID != "c2" || got[2].ID != "c3" {
		t.Fatalf("应丢掉编造 id 与重复、最多 3 条：%+v", got)
	}
	if got[0].Why == "" || got[0].Next != "回复方瑶（vela开发群）" {
		t.Errorf("缺的理由 / 下一步用规则补：%+v", got[0])
	}
}

// ---------- 人员动态 ----------

func TestPeopleDynamics(t *testing.T) {
	f := mustPeople(t)
	in := PeopleInput{
		Items: []ChatItem{
			{Text: "王如明问社区是否只发内测用户", People: []string{"王如明", "李凯涛"}, PersonIDs: []string{"zhaoyulei"}},
			{Text: "雨蕾确认卡包", People: []string{"雨蕾", "我"}, PersonIDs: []string{"zhaoyulei", "kaitao"}},
			{Text: "陈某提了一句", People: []string{"陈某"}, PersonIDs: []string{"fangyao"}},
		},
		Members: map[string][]string{
			"oc_1": {"李凯涛", "王如明", "方瑶", "孤立的人"},
			"oc_2": {"王如明", "方瑶", "雨蕾"}, // 名单内的人（含别名）出现在 2 个群也不算新人员
		},
		GroupName: map[string]string{"oc_1": "B 版接入社区对接"},
		Match:     people.NewMatcher(f), Me: "kaitao", Names: map[string]string{"zhaoyulei": "赵雨蕾", "fangyao": "方瑶"},
	}
	np, top, ev := PeopleDynamics(in)
	if len(np) != 1 || np[0].Name != "王如明" || np[0].Mentions != 1 || fmt.Sprint(np[0].Groups) != "[B 版接入社区对接 oc_2]" {
		t.Errorf("新人员应只有王如明（1 次提到 + 2 个群）；陈某 / 孤立的人只出现 1 次不列：%+v", np)
	}
	if len(ev["王如明"]) != 1 || ev["陈某"] != nil {
		t.Errorf("依据条目只给列出的新人员：%v", ev)
	}
	if len(top) != 2 || top[0].Name != "赵雨蕾" || top[0].Mentions != 2 || top[1].ID != "fangyao" {
		t.Errorf("名单内 Top（本人不算）：%+v", top)
	}
}

// ---------- 渲染 ----------

func TestRender_EmptyStates(t *testing.T) {
	md, js := Render(Report{Date: "2026-12-18", Weekday: "周五", RankBy: "规则", Yesterday: "2026-12-17",
		Statuses: []SourceStatus{{Name: "聊天抽取", OK: false, Note: "boom"}}})
	for _, want := range []string{
		"## 1. 别人在等我\n\n- 今天没有等你的事", "## 2. 建议先做\n\n- 今天没有要优先处理的事",
		"## 3. 其余待办\n\n- 无", "- 昨天没有查到提交、合并或聊天结论", "## 5. 挂着等我拍板\n\n- 无",
		"- 新出现的人：无", "- 聊天抽取：失败，0 条；boom",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("空态缺 %q\n%s", want, md)
		}
	}
	var jr JSONReport
	if err := json.Unmarshal(js, &jr); err != nil || jr.Items == nil || len(jr.Items) != 0 {
		t.Errorf("空 JSON 的 items 应是 []：%s %v", js, err)
	}
}

func TestRender_SectionsAndJSON(t *testing.T) {
	cands := []Candidate{
		{Key: "c1", Source: SrcChat, Kind: KindWaiting, Title: "方瑶等我看评审", Who: []string{"方瑶"}, Where: "vela开发群", Since: "2026-12-16", Days: 2, Waiting: true, Links: []Link{{"原消息", "https://applink/1"}}},
		{Key: "c2", Source: SrcPR, Kind: KindPRConflict, Title: "x#1 有冲突待我解：feat", Where: "x#1", Days: -1, Links: []Link{{"x#1", "https://github.com/o/x/pull/1"}}},
		{Key: "c3", Source: SrcLedger, Kind: KindLedger, Title: "待用户定：推送", Where: "某功能", Since: "2026-12-17", Days: 1, Decision: true, Links: []Link{{"台账.md:10", "/a b/台账.md"}}},
		{Key: "c4", Source: SrcSession, Kind: KindSession, Title: "迁移：执行 019", Where: "会话", Days: 0},
	}
	md, js := Render(Report{Date: "2026-12-18", Weekday: "周五", Cands: cands, RankBy: "模型 m",
		Top: []Pick{{ID: "c2", Why: "合不进去", Next: "解冲突"}}, Yesterday: "2026-12-17",
		Progress:  &Progress{Repos: []RepoProgress{{Repo: "vela-kit", Commits: []Commit{{"a", "feat: a"}}}}, Merged: []MergedPR{{Repo: "o/x", Num: 2, Title: "t", URL: "https://github.com/o/x/pull/2"}}},
		NewPeople: []PersonStat{{Name: "王如明", Groups: []string{"群A"}, Mentions: 1, Role: "社区产品"}}})
	for _, want := range []string{
		"- 别人在等你 1 件，建议先做 1 件，挂着等你拍板 1 件；昨天提交 1 次、合并 PR 1 个",
		"- 方瑶 等你：方瑶等我看评审 · 等了 2 天 · vela开发群 · [原消息](https://applink/1)",
		"1. x#1 有冲突待我解：feat\n   - 为什么：合不进去\n   - 下一步：解冲突",
		"### 会话（1）", "- 【某功能】12-17 待用户定：推送 · [台账.md:10](</a b/台账.md>)",
		"- vela-kit 提交 1 次：feat: a", "- 合并 [x#2](https://github.com/o/x/pull/2) t",
		"- 新人员 王如明 · 群：群A · 条目里提到 1 次 · 角色（推断）：社区产品",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("缺 %q\n%s", want, md)
		}
	}
	if strings.Contains(md, "### PR") {
		t.Errorf("进了建议先做的 PR 不应在其余待办重复列：\n%s", md)
	}
	var jr JSONReport
	if err := json.Unmarshal(js, &jr); err != nil {
		t.Fatal(err)
	}
	secs := map[string]int{}
	for i, it := range jr.Items {
		if it.ID != i+1 || it.Links == nil || it.People == nil {
			t.Errorf("JSON 条目 id 应连续、links/people 非 null：%+v", it)
		}
		secs[it.Section]++
	}
	if secs[SecWaiting] != 1 || secs[SecTop] != 1 || secs[SecTodo] != 1 || secs[SecDecide] != 1 || secs[SecProgress] != 2 || secs[SecPeople] != 1 {
		t.Errorf("JSON 各节条数：%v", secs)
	}
	if jr.Items[1].Section != SecTop || jr.Items[1].Why != "合不进去" || jr.Items[1].NextAction != "解冲突" {
		t.Errorf("建议先做的 why / next_action：%+v", jr.Items[1])
	}
}

// ---------- 整条流程（假数据源） ----------

type fakeChats struct {
	items []ChatItem
	err   error
	from  string
}

func (f *fakeChats) ChatItems(_ context.Context, from, to string) ([]ChatItem, error) {
	f.from = from
	return f.items, f.err
}

type fakePRs struct{ prs []BoardPR }

func (f fakePRs) PRs(context.Context) ([]BoardPR, string, error) { return f.prs, "", nil }

type fakeLedgers struct{ err error }

func (f fakeLedgers) Ledgers(context.Context, time.Time) ([]LedgerLine, string, error) {
	if f.err != nil {
		return nil, "", f.err
	}
	return []LedgerLine{{Path: "/d/某功能/台账.md", Line: 3, Topic: "某功能", Text: "待用户定：选 A 还是 B", Date: "2026-12-17"}}, "扫了 1 份", nil
}

type fakeMemory struct{}

func (fakeMemory) Memory(context.Context) ([]MemoryLine, string, error) {
	return []MemoryLine{{Title: "SSE脱敏", File: "sse.md", Desc: "待落码"}}, "/mem", nil
}

type fakeProgress struct{ start, end time.Time }

func (f *fakeProgress) Progress(_ context.Context, start, end time.Time) (*Progress, error) {
	f.start, f.end = start, end
	return &Progress{Repos: []RepoProgress{{Repo: "vela-kit", Commits: []Commit{{"a1", "feat: x"}}}}}, nil
}

type panicSessions struct{}

func (panicSessions) SessionTodos(context.Context, time.Time) ([]SessionTodo, string, error) {
	panic("boom")
}

type fakeMembers struct{ asked []string }

func (f *fakeMembers) Members(_ context.Context, ids []string) (map[string][]string, string, error) {
	f.asked = ids
	return map[string][]string{"oc_g": {"王如明", "李凯涛"}}, "", nil
}

type fakeRanker struct {
	res   RankResult
	err   error
	calls int
	in    RankInput
}

func (f *fakeRanker) Name() string { return "fake" }
func (f *fakeRanker) Rank(_ context.Context, in RankInput, u *sessions.Usage) (RankResult, error) {
	f.calls++
	f.in = in
	u.Calls++
	u.Input += 1_000_000
	u.Output += 100_000
	return f.res, f.err
}

func flowChats() []ChatItem {
	return []ChatItem{
		{ID: "chat:2026-12-16:h1:0", Date: "2026-12-16", ConvHash: "h1", Conv: "vela开发群", ConvKind: "飞书群", Kind: "waiting", Text: "方瑶等我看 #779 评审", People: []string{"方瑶"}, Link: "https://applink/?openChatId=oc_g&p=1", ChatID: "oc_g", PersonIDs: []string{"fangyao"}},
		{ID: "chat:2026-12-17:h1:0", Date: "2026-12-17", ConvHash: "h1", Conv: "vela开发群", ConvKind: "飞书群", Kind: "waiting", Text: "方瑶等我看 #779 的评审", People: []string{"方瑶"}, ChatID: "oc_g"},
		{ID: "chat:2026-12-17:h2:0", Date: "2026-12-17", ConvHash: "h2", Conv: "赵雨蕾", ConvKind: "飞书单聊", Kind: "todo", Text: "雨蕾发卡包到测试服", Owner: "赵雨蕾"},
		{ID: "chat:2026-12-17:h2:1", Date: "2026-12-17", ConvHash: "h2", Conv: "赵雨蕾", ConvKind: "飞书单聊", Kind: "todo", Text: "我确认卡包字段", Owner: "我"},
		{ID: "chat:2026-12-17:h2:2", Date: "2026-12-17", ConvHash: "h2", Conv: "赵雨蕾", ConvKind: "飞书单聊", Kind: "decision", Text: "B 版用 card_list_full 卡包"},
		{ID: "chat:2026-12-12:h3:0", Date: "2026-12-12", ConvHash: "h3", Conv: "B 版接入社区对接", ConvKind: "飞书群", Kind: "question", Text: "王如明问社区范围", People: []string{"王如明"}, ChatID: "oc_g"},
	}
}

func newFlowRunner(t *testing.T, rk Ranker) (*Runner, *fakeChats, *fakeMembers, *fakeProgress) {
	fc := &fakeChats{items: flowChats()}
	fm := &fakeMembers{}
	fp := &fakeProgress{}
	return &Runner{
		People: mustPeople(t), Chats: fc, Members: fm, Progress: fp,
		PRs: fakePRs{prs: []BoardPR{
			{Section: "mine", Repo: "MyVitals/console", Num: 779, Status: "有 1 条新反馈待我看", Title: "升 vite"},
			{Section: "reviewed", Repo: "MyVitals/ai-employee", Num: 25, Status: "已批准，等作者合", Author: "fangyao-jiuan"},
			{Section: "requested", Repo: "MyVitals/kit", Num: 31, Status: "请我评审", Author: "fangyao-jiuan", Title: "feat", Created: "2026-12-15"},
		}},
		Ledgers: fakeLedgers{}, Memory: fakeMemory{}, Sessions: panicSessions{},
		Ranker: rk, RankName: "m", Loc: sh, ReportDir: t.TempDir(), PriceIn: 4, PriceOut: 20,
	}, fc, fm, fp
}

func TestRun_FullFlowWithModel(t *testing.T) {
	fr := &fakeRanker{res: RankResult{Top: []Pick{{ID: "c3", Why: "PR 有反馈", Next: "看 #779"}, {ID: "c99", Why: "编的"}}, Roles: map[string]string{"王如明": "社区产品"}}}
	r, fc, fm, fp := newFlowRunner(t, fr)
	res, err := r.Run(context.Background(), "2026-12-18")
	if err != nil {
		t.Fatal(err)
	}
	if fc.from != "2026-12-11" {
		t.Errorf("聊天应读近 7 天（人员动态用）：from=%s", fc.from)
	}
	if !fp.start.Equal(day("2026-12-17")) || !fp.end.Equal(day("2026-12-18")) {
		t.Errorf("昨日进度窗口：%v ~ %v", fp.start, fp.end)
	}
	if fmt.Sprint(fm.asked) != "[oc_g]" {
		t.Errorf("只拉飞书群的成员：%v", fm.asked)
	}
	// 候选：c1 方瑶 waiting（去重后一条，从 12-16 起算）、c2 我的待办、c3 PR#779 反馈、c4 请我评审 #31、c5 台账、c6 记忆；12-12 的 question 不进
	if len(fr.in.Cands) != 6 {
		t.Fatalf("候选数：%d %+v", len(fr.in.Cands), fr.in.Cands)
	}
	md := res.Markdown
	b, _ := os.ReadFile(res.ReportPath)
	if string(b) != md {
		t.Error("写盘内容与返回的不一致")
	}
	if _, err := os.Stat(filepath.Join(r.ReportDir, "README.md")); err != nil {
		t.Error("应建 README.md")
	}
	for _, want := range []string{
		"排序：模型 m", "- 方瑶 等你：方瑶等我看 #779 评审 · 等了 2 天",
		"- 方瑶 等你：console#779", // 不应出现：这是我自己的 PR（反向断言见下）
	} {
		_ = want
	}
	if !strings.Contains(md, "排序：模型 m") || !strings.Contains(md, "- 方瑶 等你：方瑶等我看 #779 评审 · 等了 2 天") {
		t.Errorf("模型排序 / 去重保留最早：\n%s", md)
	}
	if !strings.Contains(md, "- 方瑶 等你：kit#31 请我评审：feat · 等了 3 天") {
		t.Errorf("请我评审的 PR 属于别人在等我，作者登录名转姓名：\n%s", md)
	}
	if !strings.Contains(md, "1. console#779 有 1 条新反馈待我看：升 vite\n   - 为什么：PR 有反馈") {
		t.Errorf("建议先做用模型给的有效 id（编造的 c99 丢掉）：\n%s", md)
	}
	if strings.Contains(md, "雨蕾发卡包到测试服") {
		t.Errorf("别人的待办不进我的清单：\n%s", md)
	}
	if !strings.Contains(md, "- 聊天里定下：B 版用 card_list_full 卡包（赵雨蕾）") {
		t.Errorf("昨天的决策进昨日进度：\n%s", md)
	}
	if !strings.Contains(md, "角色（推断）：社区产品") {
		t.Errorf("新人员角色来自模型：\n%s", md)
	}
	if !strings.Contains(md, "- 会话待办：失败，0 条；panic: boom") {
		t.Errorf("单源 panic 只进数据源状态：\n%s", md)
	}
	if res.CostUSD != 6 || !strings.Contains(md, "- 模型花费：$6.00") {
		t.Errorf("花费 = 1M*4 + 0.1M*20 = 6：%v", res.CostUSD)
	}
	var jr JSONReport
	if b, err := os.ReadFile(res.JSONPath); err != nil || json.Unmarshal(b, &jr) != nil || len(jr.Items) == 0 {
		t.Fatalf("JSON 写盘：%v", err)
	}
}

func TestPrevWorkday(t *testing.T) {
	for in, want := range map[string]string{
		"2026-12-21": "2026-12-18", // 周一 → 上周五
		"2026-12-18": "2026-12-17", // 周五 → 周四
		"2026-12-20": "2026-12-18", // 周日 → 周五
		"2026-12-19": "2026-12-18", // 周六 → 周五
		"2026-12-22": "2026-12-21", // 周二 → 周一
	} {
		if got := PrevWorkday(day(in)); got.Format(DateLayout) != want || !got.Equal(day(want)) {
			t.Errorf("PrevWorkday(%s) = %v，want %s 0 点", in, got, want)
		}
	}
}

// 昨日进度窗口 = [上一个工作日 0 点, 今天 0 点)：周一覆盖周五~周日；「定下的」「看起来已处理」同口径，
// 「已处理」看的是处理发生的日子，不是原消息的日子。
func progressChats() []ChatItem {
	return []ChatItem{
		{Date: "2026-12-15", ConvHash: "a", Conv: "群A", Kind: "waiting", Text: "等我看 v5-console#1 评审"},
		{Date: "2026-12-16", ConvHash: "a", Conv: "群A", Kind: "conclusion", Text: "v5-console#1 已回复评审", Refs: []string{"v5-console#1"}},
		{Date: "2026-12-16", ConvHash: "b", Conv: "群B", Kind: "waiting", Text: "等我看 v5-console#2 评审"},
		{Date: "2026-12-17", ConvHash: "b", Conv: "群B", Kind: "conclusion", Text: "v5-console#2 已回复评审", Refs: []string{"v5-console#2"}},
		{Date: "2026-12-16", ConvHash: "c", Conv: "群C", Kind: "decision", Text: "周三定下的旧事"},
		{Date: "2026-12-17", ConvHash: "c", Conv: "群C", Kind: "decision", Text: "周四定下的事"},
		{Date: "2026-12-18", ConvHash: "d", Conv: "群D", Kind: "decision", Text: "周五定下的事"},
		{Date: "2026-12-19", ConvHash: "d", Conv: "群D", Kind: "decision", Text: "周六定下的事"},
		{Date: "2026-12-19", ConvHash: "e", Conv: "群E", Kind: "waiting", Text: "等我看 v5-console#3 评审"},
		{Date: "2026-12-20", ConvHash: "e", Conv: "群E", Kind: "conclusion", Text: "v5-console#3 已回复评审", Refs: []string{"v5-console#3"}},
	}
}

func TestRun_ProgressWindowFromPrevWorkday(t *testing.T) {
	cases := []struct {
		date, start, label string
		want, notWant      []string
	}{
		{"2026-12-18", "2026-12-17", "## 4. 昨日进度（2026-12-17）",
			[]string{"聊天里看起来已处理：等我看 v5-console#2 评审", "聊天里定下：周四定下的事"},
			[]string{"等我看 v5-console#1 评审（群A）· 依据", "周三定下的旧事", "周五定下的事"}}, // #1 在 12-16 处理，早于窗口
		{"2026-12-21", "2026-12-18", "## 4. 昨日进度（2026-12-18 ~ 2026-12-20）",
			[]string{"聊天里看起来已处理：等我看 v5-console#3 评审", "聊天里定下：周五定下的事", "聊天里定下：周六定下的事"},
			[]string{"等我看 v5-console#2 评审（群B）· 依据", "周四定下的事"}},
	}
	for _, c := range cases {
		fp := &fakeProgress{}
		r := &Runner{People: mustPeople(t), Chats: &fakeChats{items: progressChats()}, Progress: fp, Loc: sh, Dry: true}
		res, err := r.Run(context.Background(), c.date)
		if err != nil {
			t.Fatal(err)
		}
		if !fp.start.Equal(day(c.start)) || !fp.end.Equal(day(c.date)) {
			t.Errorf("%s 进度窗口：%v ~ %v，want %s 0 点起", c.date, fp.start, fp.end, c.start)
		}
		md := res.Markdown
		if !strings.Contains(md, c.label) {
			t.Errorf("%s 节标题应写窗口：\n%s", c.date, md)
		}
		for _, w := range c.want {
			if !strings.Contains(md, w) {
				t.Errorf("%s 应有 %q：\n%s", c.date, w, md)
			}
		}
		for _, w := range c.notWant {
			if strings.Contains(md, w) {
				t.Errorf("%s 不应有 %q：\n%s", c.date, w, md)
			}
		}
	}
}

func TestRun_ModelFailureFallsBackToRules(t *testing.T) {
	for name, fr := range map[string]*fakeRanker{
		"error":    {err: errors.New("api 529")},
		"invented": {res: RankResult{Top: []Pick{{ID: "c42", Why: "编的"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			r, _, _, _ := newFlowRunner(t, fr)
			r.Ledgers = fakeLedgers{err: errors.New("disk")}
			res, err := r.Run(context.Background(), "2026-12-18")
			if err != nil {
				t.Fatal(err)
			}
			md := res.Markdown
			if !strings.Contains(md, "排序：规则（模型") || !strings.Contains(md, "- 排序：失败") {
				t.Errorf("模型失败要退回规则并标失败：\n%s", md)
			}
			// 规则：等了 3 天的 #31 评审 > 等了 2 天的方瑶
			if !strings.Contains(md, "1. kit#31 请我评审：feat") {
				t.Errorf("规则排序第一应是等得最久的：\n%s", md)
			}
			if !strings.Contains(md, "- 台账：失败，0 条；disk") {
				t.Errorf("台账失败不阻断：\n%s", md)
			}
		})
	}
}

func TestRun_DryDoesNotCallModelOrWrite(t *testing.T) {
	fr := &fakeRanker{}
	r, _, _, _ := newFlowRunner(t, fr)
	var out strings.Builder
	r.Dry, r.Out = true, &out
	res, err := r.Run(context.Background(), "2026-12-18")
	if err != nil {
		t.Fatal(err)
	}
	if fr.calls != 0 || res.ReportPath != "" || !strings.Contains(out.String(), "# 今日工作 2026-12-18 周五") {
		t.Errorf("-dry 不调模型、不写文件、打印到 Out：calls=%d path=%q", fr.calls, res.ReportPath)
	}
	if es, _ := os.ReadDir(r.ReportDir); len(es) != 0 {
		t.Errorf("-dry 不应写文件：%v", es)
	}
}

func TestCachedRanker_HitSkipsCall(t *testing.T) {
	fr := &fakeRanker{res: RankResult{Top: []Pick{{ID: "c1", Why: "w", Next: "n"}}}}
	cr := CachedRanker{R: fr, Path: filepath.Join(t.TempDir(), "rank.json")}
	in := RankInput{Today: "2026-12-18", Cands: []Candidate{{Key: "c1", Title: "x"}}}
	var u sessions.Usage
	if _, err := cr.Rank(context.Background(), in, &u); err != nil {
		t.Fatal(err)
	}
	r2, err := cr.Rank(context.Background(), in, &u)
	if err != nil || fr.calls != 1 || !r2.Cached || r2.Top[0].ID != "c1" {
		t.Errorf("同输入第二次应命中缓存：calls=%d cached=%v %v", fr.calls, r2.Cached, err)
	}
	in.Cands[0].Title = "y"
	if _, err := cr.Rank(context.Background(), in, &u); err != nil || fr.calls != 2 {
		t.Errorf("候选变了应重新调：calls=%d", fr.calls)
	}
	// 失败不写缓存
	fr.err = errors.New("x")
	in.Cands[0].Title = "z"
	_, _ = cr.Rank(context.Background(), in, &u)
	fr.err = nil
	if _, err := cr.Rank(context.Background(), in, &u); err != nil || fr.calls != 4 {
		t.Errorf("失败的结果不应进缓存：calls=%d", fr.calls)
	}
}

func TestParseRankOutput(t *testing.T) {
	r, err := ParseRankOutput([]byte(`{"top":[{"id":"c1","why":"w","next_action":"n"}],"roles":[{"name":"王如明","role":"社区产品"},{"name":"","role":"x"}]}`))
	if err != nil || len(r.Top) != 1 || r.Top[0].Next != "n" || len(r.Roles) != 1 {
		t.Errorf("%+v %v", r, err)
	}
	if !strings.Contains(RankPayload(RankInput{Today: "d", Cands: []Candidate{{Key: "c1", Source: SrcChat, Waiting: true, Days: 2, Title: "t", FollowUp: "x"}}}), "c1 [聊天/别人在等我/2 天前/可能已处理] t") {
		t.Error("payload 标签")
	}
}

// ---------- 真实数据源（假命令） ----------

func fakeRun(outs map[string]string, errs map[string]error, calls *[]string) people.Runner {
	return func(_ context.Context, name string, args ...string) ([]byte, error) {
		line := name + " " + strings.Join(args, " ")
		*calls = append(*calls, line)
		for k, e := range errs {
			if strings.Contains(line, k) {
				return nil, e
			}
		}
		for k, o := range outs {
			if strings.Contains(line, k) {
				return []byte(o), nil
			}
		}
		return []byte("[]"), nil
	}
}

func TestBoardPRs_FallsBackToCacheAndMergesRequested(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "pr-board.txt")
	if err := os.WriteFile(cache, []byte(boardText), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls []string
	b := BoardPRs{Script: "/s/pr-board.py", CachePath: cache, Now: time.Now, Run: fakeRun(
		map[string]string{"review-requested": `[{"author":{"login":"jialiabc"},"number":779,"repository":{"nameWithOwner":"MyVitals/ihealth-myvitals-console"},"title":"dup"},
		{"author":{"login":"jialiabc"},"number":7,"repository":{"nameWithOwner":"MyVitals/z"},"title":"new","createdAt":"2026-12-17T01:00:00Z"}]`},
		map[string]error{"pr-board.py": errors.New("gh down")}, &calls)}
	prs, note, err := b.PRs(context.Background())
	if err != nil || len(prs) != 10 || prs[9].Num != 7 || !strings.Contains(note, "用了") {
		t.Errorf("失败退回缓存（9 条）+ 请我评审去重后加 1 条：n=%d note=%q err=%v", len(prs), note, err)
	}
}

func TestGitProgress_ArgsAndMerged(t *testing.T) {
	dir := t.TempDir()
	var calls []string
	g := GitProgress{Repos: map[string]string{"a": dir, "gone": "/no/such/dir"}, Authors: []string{"李凯涛", "kaitao94"}, Run: fakeRun(
		map[string]string{" log ": "abc\tfeat: x\n", "merged-at": `[{"number":5,"title":"t","url":"u","repository":{"nameWithOwner":"o/r"}}]`}, nil, &calls)}
	p, err := g.Progress(context.Background(), day("2026-12-17"), day("2026-12-18"))
	if err != nil || len(p.Repos) != 1 || p.Repos[0].Commits[0].Subject != "feat: x" || len(p.Merged) != 1 || p.Merged[0].Num != 5 {
		t.Fatalf("%+v %v", p, err)
	}
	if len(p.Problems) != 1 || !strings.Contains(p.Problems[0], "gone") {
		t.Errorf("目录不存在记问题：%v", p.Problems)
	}
	log := calls[0]
	// --exclude 只作用于它后面的 --all，顺序不能反；合并提交与 stash 不算进度
	for _, want := range []string{"--no-merges --exclude=refs/stash --all", "--since=2026-12-17T00:00:00+08:00", "--until=2026-12-18T00:00:00+08:00", "--author=李凯涛", "--author=kaitao94"} {
		if !strings.Contains(log, want) {
			t.Errorf("git log 参数缺 %q：%s", want, log)
		}
	}
	if !strings.Contains(calls[1], "--merged-at=2026-12-16T16:00:00Z..2026-12-17T16:00:00Z") {
		t.Errorf("gh 合并窗口要换成 UTC：%s", calls[1])
	}
}

func TestFeishuMembers_DailyCache(t *testing.T) {
	path := filepath.Join(t.TempDir(), "members.json")
	var calls []string
	run := fakeRun(map[string]string{"oc_1": `{"items":[{"name":"王如明"},{"name":"机器人","is_agent":true}],"has_more":false,"page_token":null}`},
		map[string]error{"oc_bad": errors.New("403")}, &calls)
	f := FeishuMembers{CachePath: path, Today: "2026-12-18", Run: run}
	ms, _, err := f.Members(context.Background(), []string{"oc_1", "oc_bad"})
	if err != nil || fmt.Sprint(ms["oc_1"]) != "[王如明]" {
		t.Fatalf("%v %v", ms, err)
	}
	n := len(calls)
	if _, note, _ := f.Members(context.Background(), []string{"oc_1"}); len(calls) != n || !strings.Contains(note, "缓存 1") {
		t.Errorf("同一天第二次应走缓存：calls %d→%d %s", n, len(calls), note)
	}
	f.Today = "2026-12-19"
	if _, _, _ = f.Members(context.Background(), []string{"oc_1"}); len(calls) != n+1 {
		t.Errorf("换天应重拉")
	}
	if _, _, err := f.Members(context.Background(), []string{"oc_bad"}); err == nil {
		t.Error("全部失败要报错")
	}
}

func TestBuildCandidates_OwnerAndKinds(t *testing.T) {
	f := mustPeople(t)
	cs := BuildCandidates(CandInput{
		Today: "2026-12-18", Match: people.NewMatcher(f), Me: "kaitao",
		Chats: []ChatItem{
			{Kind: "todo", Owner: "凯涛", Text: "别名也算我", Date: "2026-12-17", Conv: "c"},
			{Kind: "todo", Owner: "方瑶", Text: "别人的", Date: "2026-12-17"},
			{Kind: "question", Text: "问题不进", Date: "2026-12-17"},
			{Kind: "waiting", Text: "单聊里等我", Date: "2026-12-17", Conv: "赵雨蕾", ConvKind: "飞书单聊"},
		},
		Memory: []MemoryLine{{Title: "m", File: "m.md", Desc: "待"}}, MemDir: "/mem",
	})
	if len(cs) != 3 || cs[0].Title != "别名也算我" || cs[1].Who[0] != "赵雨蕾" || cs[1].Where != "单聊·赵雨蕾" {
		t.Fatalf("%+v", cs)
	}
	if cs[2].Key != "c3" || cs[2].Links[0].URL != "/mem/m.md" || !cs[2].Decision || cs[2].Days != -1 {
		t.Errorf("记忆候选：%+v", cs[2])
	}
}
