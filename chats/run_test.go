package chats

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kaitao94/work-kg/people"
	"github.com/kaitao94/work-kg/query"
	"github.com/kaitao94/work-kg/sessions"
	"github.com/kaitao94/work-kg/store"
)

const peopleYAML = `
me: kaitao
people:
  - {id: kaitao, name: 李凯涛, aliases: [凯涛]}
  - {id: fangyao, name: 方瑶}
  - {id: baolei, name: 包磊, aliases: [包总]}
repos:
  - {id: v5-console, github: MyVitals/ihealth-myvitals-console}
  - {id: vela-kit, github: MyVitals/ihealth-vela-backend-kit}
chat_ignore: [云服务成本通知]
`

func mustPeople(t *testing.T) *people.File {
	t.Helper()
	f, err := people.Parse([]byte(peopleYAML))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func at(h, m int) time.Time { return time.Date(2026, 12, 17, h, m, 0, 0, sh) }

func TestResolve(t *testing.T) {
	r := NewResolver(mustPeople(t))
	c := &Conv{Key: "oc_1", Name: "vela开发群", Kind: "飞书群", Date: "2026-12-17", Msgs: []Message{
		{Time: at(10, 0), Sender: "方瑶", SenderType: "user", Content: "ihealth-vela-backend-kit 的 #31 有评审意见了", Link: "https://applink/1"},
		{Time: at(10, 5), Sender: "晨会助手", SenderType: "app", Content: "[卡片] 晨会", Link: "https://applink/2"},
	}}
	es := r.Resolve(c, []Item{
		{Kind: "waiting", Text: "方瑶等我看 #31 的评审意见", People: []string{"方瑶", "李凯涛"}, Refs: []string{"#31"}, Msg: 1},
		{Kind: "todo", Text: "包总要补发版说明", Owner: "包总", People: []string{"包磊"}, Refs: []string{"v5-console#12", "发版"}, Msg: 2},
		{Kind: "todo", Text: "我来改接口", Owner: "我", Msg: 99},
	})
	if len(es) != 3 {
		t.Fatal(len(es))
	}
	w := es[0]
	if w.Link != "https://applink/1" || w.Time != "2026-12-17 10:00" || !w.Mine {
		t.Errorf("waiting 条目链接 / 时间 / 归属不对：%+v", w)
	}
	if fmt.Sprint(w.PersonIDs) != "[fangyao]" || fmt.Sprint(w.Others) != "[方瑶]" {
		t.Errorf("本人不应进人 / 相关人：%v %v", w.PersonIDs, w.Others)
	}
	// 会话正文只出现一个仓（vela-kit）→ 只写 #31 的 PR 归到它；另一条 refs 写了 v5-console，会话就有两个仓了吗？
	// convRepo 合并 refs 与正文：v5-console（refs）+ vela-kit（正文）= 两个 → 不猜
	if len(w.PRs) != 1 || w.PRs[0].Repo != "" {
		t.Errorf("会话里出现两个仓时 #N 不应猜仓：%+v", w.PRs)
	}
	o := es[1]
	if o.Mine || fmt.Sprint(o.PersonIDs) != "[baolei]" || fmt.Sprint(o.RepoIDs) != "[v5-console]" {
		t.Errorf("别人的待办：mine=%v people=%v repos=%v", o.Mine, o.PersonIDs, o.RepoIDs)
	}
	if len(o.PRs) != 1 || o.PRs[0].Repo != "MyVitals/ihealth-myvitals-console" || o.PRs[0].Num != 12 {
		t.Errorf("仓名#N 应解析到 github：%+v", o.PRs)
	}
	m := es[2]
	if !m.Mine || m.Link != "" || m.Time != "2026-12-17" {
		t.Errorf("msg 越界应无链接、时间退回日期；owner=我 应算我的待办：%+v", m)
	}

	// 只有一个仓时 #N 归到它
	es = r.Resolve(c, []Item{{Kind: "waiting", Text: "等我看 #31", Refs: []string{"#31"}, Msg: 1}})
	if len(es[0].PRs) != 1 || es[0].PRs[0].Repo != "MyVitals/ihealth-vela-backend-kit" {
		t.Errorf("会话只出现一个仓时 #N 应归到它：%+v", es[0].PRs)
	}
	// 同一 PR 写法不同只留一个
	es = r.Resolve(c, []Item{{Kind: "waiting", Text: "看 ihealth-vela-backend-kit#31", Refs: []string{"MyVitals/ihealth-vela-backend-kit#31", "vela-kit#31"}}})
	if len(es[0].PRs) != 1 {
		t.Errorf("同一 PR 不同写法应去重：%+v", es[0].PRs)
	}
	if got := reportLine(&Entry{Item: Item{Kind: "question", Text: "q"}, Conv: &Conv{Name: "赵雨蕾", Kind: "飞书单聊"}}); !strings.Contains(got, " · 单聊·赵雨蕾 · ") {
		t.Errorf("单聊要标出来：%s", got)
	}
	// 写了不认识的仓名不查
	es = r.Resolve(c, []Item{{Kind: "question", Text: "issue#3 怎么办", Refs: []string{"issue#3"}}})
	if len(es[0].PRs) != 0 {
		t.Errorf("不认识的仓名不应查：%+v", es[0].PRs)
	}
}

func TestMatchTopicsAndWorkLine(t *testing.T) {
	topics := []Topic{{"推送", "../推送/README.md"}, {"Vela接口协议", "../Vela接口协议/台账.md"}, {"Vela后端员工流程", "../Vela后端员工流程/README.md"}}
	got := MatchTopics("vela接口协议里的推送字段", topics)
	if len(got) != 2 || got[0].Name != "Vela接口协议" || got[1].Name != "推送" {
		t.Errorf("长名优先、不分大小写：%v", got)
	}
	if got := MatchTopics("午饭吃啥", topics); len(got) != 0 {
		t.Errorf("不该命中：%v", got)
	}
	line := WorkLine([]PRStatus{{Repo: "MyVitals/ai-employee", Num: 7, State: "MERGED", Title: "修复"}, {Num: 9}}, topics[:1])
	for _, w := range []string{"[MyVitals/ai-employee#7](https://github.com/MyVitals/ai-employee/pull/7) MERGED「修复」", "话题 [推送](../推送/README.md)", "#9 定位不到仓"} {
		if !strings.Contains(line, w) {
			t.Errorf("关联工作缺 %q：%s", w, line)
		}
	}
	if got := WorkLine(nil, nil); got != "未关联到在途工作" {
		t.Error(got)
	}
	if got := WorkLine([]PRStatus{{Num: 5}}, nil); got != "未关联到在途工作（#5 定位不到仓，未查）" {
		t.Error(got)
	}
	if got := WorkLine([]PRStatus{{Repo: "a/b", Num: 1, Err: "boom"}}, nil); !strings.Contains(got, "查询失败") {
		t.Error(got)
	}
}

func TestLoadTopics(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"推送", "_模板", "每日聊天", "个人议题资讯"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(root, "推送", "README.md"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "个人议题资讯", "台账.md"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(root, "个人议题资讯", "README.md"), []byte("x"), 0o644)
	ts, err := LoadTopics(root, filepath.Join(root, "每日聊天"))
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(ts) != "[{个人议题资讯 ../个人议题资讯/台账.md} {推送 ../推送/README.md}]" {
		t.Errorf("话题应跳过 _ 开头与日报自身目录，台账优先：%v", ts)
	}
}

func TestRenderReport(t *testing.T) {
	c := &Conv{Name: "vela开发群"}
	out := RenderReport(DayReport{
		Date: "2026-12-17", FeishuConvs: 2, FeishuMsgs: 30, InboxFiles: 1,
		Entries: []Entry{
			{Item: Item{Kind: "todo", Text: "我改接口", Owner: "我"}, Conv: c, Mine: true, Link: "https://applink/1", Work: "话题 [推送](../推送/README.md)"},
			{Item: Item{Kind: "waiting", Text: "方瑶等评审"}, Conv: c, Mine: true, Others: []string{"方瑶"}, Link: "https://applink/2"},
			{Item: Item{Kind: "decision", Text: "周五发版"}, Conv: c, Others: []string{"包磊", "方瑶"}},
			{Item: Item{Kind: "conclusion", Text: "超时是网关切的"}, Conv: &Conv{Name: "微信-张三"}, Link: "/inbox/done/2026-12-17/微信 张三 (2).txt"},
			{Item: Item{Kind: "todo", Text: "补发版说明", Owner: "包磊"}, Conv: c},
		},
		Images: []string{"/inbox/done/2026-12-17/截图 (1).png"},
		Notes:  []string{"「大群」当天消息超过 400 条，只读了最近 400 条"},
	})
	want := []string{
		"# 每日聊天 2026-12-17",
		"飞书 2 个会话（30 条消息）、收件箱 1 个文件；抽出 5 条",
		"## 等我回复 / 我的待办\n\n- 等我：方瑶等评审 · vela开发群 · 方瑶 · [原消息](https://applink/2) · 未关联到在途工作\n- 我改接口 · vela开发群 · — · [原消息](https://applink/1) · 话题 [推送](../推送/README.md)\n",
		"## 决策与结论\n\n- 周五发版 · vela开发群 · 包磊、方瑶 · 无原消息链接 · 未关联到在途工作\n- 结论：超时是网关切的 · 微信-张三 · — · [原文](</inbox/done/2026-12-17/微信 张三 (2).txt>) · 未关联到在途工作\n",
		"## 未决问题\n\n- 无\n",
		"## 别人的待办\n\n- 补发版说明（谁做：包磊） · vela开发群",
		"- 待人工转文字：[截图 (1).png](</inbox/done/2026-12-17/截图 (1).png>)", // 路径含空格、括号：<…> 包住才不断链
		"- 「大群」当天消息超过 400 条",
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("日报缺：\n%s\n---- 实际：\n%s", w, out)
		}
	}
	if strings.Contains(out, "|") {
		t.Error("日报不应有表格")
	}
}

// ---- Runner 流程：假飞书 / 假模型 / 真 SQLite ----

type fakeFeishu struct {
	metas []ChatMeta
	msgs  map[string][]Message
	fail  map[string]bool
	mu    sync.Mutex
	asked []string
}

func (f *fakeFeishu) Conversations(context.Context) ([]ChatMeta, error) { return f.metas, nil }
func (f *fakeFeishu) Messages(_ context.Context, id string, start, end time.Time, max int) ([]Message, int, error) {
	f.mu.Lock()
	f.asked = append(f.asked, id)
	f.mu.Unlock()
	if f.fail[id] {
		return nil, 0, errors.New("网关超时")
	}
	var in []Message
	for _, m := range f.msgs[id] {
		if !m.Time.Before(start) && m.Time.Before(end) {
			in = append(in, m)
		}
	}
	kept, dropped := CapLatest(in, max)
	return kept, dropped, nil
}

type fakeModel struct {
	mu    sync.Mutex
	calls int
	fail  string // 精简稿含这个子串时报错
	name  string // 模型名，空 = fake
}

func (m *fakeModel) ModelName() string {
	if m.name == "" {
		return "fake"
	}
	return m.name
}

func (m *fakeModel) Extract(_ context.Context, tr string, u *sessions.Usage) ([]Item, error) {
	m.mu.Lock()
	m.calls++
	m.mu.Unlock()
	u.Calls++
	u.Input += 1000
	u.Output += 100
	if m.fail != "" && strings.Contains(tr, m.fail) {
		return nil, errors.New("api 529")
	}
	switch {
	case strings.Contains(tr, "vela开发群"):
		return []Item{
			{Kind: "waiting", Text: "方瑶等我看 vela-kit#31 的评审意见", People: []string{"方瑶"}, Refs: []string{"vela-kit#31"}, Msg: 1},
			{Kind: "decision", Text: "周五统一发版", People: []string{"包磊"}, Msg: 2},
		}, nil
	case strings.Contains(tr, "微信-张三"):
		return []Item{{Kind: "question", Text: "Apple Health 同步口径未定", People: []string{"张三"}}}, nil
	}
	return nil, nil
}

type fakePR struct{ n int }

func (p *fakePR) PR(_ context.Context, repo string, num int) (string, string, error) {
	p.n++
	return "OPEN", fmt.Sprintf("%s 第 %d 号", repo, num), nil
}

func TestRunnerFlow(t *testing.T) {
	tmp := t.TempDir()
	inbox, reports, topics := filepath.Join(tmp, "inbox"), filepath.Join(tmp, "dev-notes", "每日聊天"), filepath.Join(tmp, "dev-notes")
	os.MkdirAll(inbox, 0o755)
	os.MkdirAll(filepath.Join(topics, "发版"), 0o755)
	os.WriteFile(filepath.Join(inbox, "2026-12-17-微信-张三.txt"), []byte("张三 10:00\nApple Health 同步口径怎么定？"), 0o644)
	os.WriteFile(filepath.Join(inbox, "2026-12-17-钉钉截图.png"), []byte{0x89}, 0o644)
	os.WriteFile(filepath.Join(inbox, "2026-12-18-微信-李四.txt"), []byte("明天的"), 0o644) // 不是这天，不动

	fs := &fakeFeishu{
		metas: []ChatMeta{
			{ID: "oc_vela", Name: "vela开发群", Mode: "group"},
			{ID: "oc_bot", Name: "包磊的AI秘书", Mode: "p2p", P2PTargetType: "bot"},
			{ID: "oc_all", Name: "全员群", Mode: "group"},
			{ID: "oc_cost", Name: "云服务成本通知", Mode: "group"},
			{ID: "oc_morning", Name: "MyVitals项目群", Mode: "group"},
			{ID: "oc_quiet", Name: "安静的群", Mode: "group"},
		},
		msgs: map[string][]Message{
			"oc_vela": {
				{Time: at(10, 0), Sender: "方瑶", SenderType: "user", Content: "@李凯涛 vela-kit#31 有评审意见了", Link: "https://applink/vela/1"},
				{Time: at(11, 0), Sender: "包磊", SenderType: "user", Content: "周五统一发版", Link: "https://applink/vela/2"},
				{Time: at(-1, 0), Sender: "包磊", SenderType: "user", Content: "前一天的"},
			},
			"oc_morning": {{Time: at(9, 0), Sender: "晨会助手", SenderType: "app", Content: "[卡片] 晨会"}},
			"oc_bot":     {{Time: at(9, 0), Sender: "x", SenderType: "user", Content: "不该读"}},
		},
	}
	st, err := store.Open(filepath.Join(tmp, "kg.db"))
	if err != nil {
		t.Fatal(err)
	}
	pn, pe, err := people.Build(mustPeople(t)) // kg_who 靠协作层的别名边找人
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Replace("people", pn, pe); err != nil {
		t.Fatal(err)
	}
	model, prs := &fakeModel{}, &fakePR{}
	newRunner := func() *Runner {
		return &Runner{People: mustPeople(t), Feishu: fs, Extractor: model, PRs: prs, Store: st, Loc: sh,
			InboxDir: inbox, ReportDir: reports, TopicsDir: topics, CachePath: filepath.Join(tmp, "chats", "cache.json"), Concurrency: 2}
	}

	// dry：只统计，不调模型、不写库、不动收件箱
	dry := newRunner()
	dry.Dry = true
	res, err := dry.RunDay(context.Background(), "2026-12-17")
	if err != nil {
		t.Fatal(err)
	}
	if res.FeishuConvs != 1 || res.FeishuMsgs != 2 || res.InboxFiles != 1 || model.calls != 0 {
		t.Fatalf("dry 统计不对：%+v calls=%d", res, model.calls)
	}
	for _, id := range fs.asked {
		if id == "oc_bot" || id == "oc_all" || id == "oc_cost" {
			t.Errorf("排除的会话不应读消息：%s", id)
		}
	}
	if _, err := os.Stat(filepath.Join(inbox, "2026-12-17-微信-张三.txt")); err != nil {
		t.Fatal("dry 不应移动收件箱文件")
	}

	r := newRunner()
	res, err = r.RunDay(context.Background(), "2026-12-17")
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 0 || res.Extracted != 2 || model.calls != 2 || r.Usage.Calls != 2 {
		t.Fatalf("应调模型 2 次（vela 群 + 微信），全机器人群不调：%+v calls=%d", res, model.calls)
	}
	if res.ByKind["waiting"] != 1 || res.ByKind["decision"] != 1 || res.ByKind["question"] != 1 {
		t.Errorf("条目分类：%v", res.ByKind)
	}
	if prs.n != 1 {
		t.Errorf("vela-kit#31 应查一次 PR：%d", prs.n)
	}
	archived := filepath.Join(inbox, "done", "2026-12-17", "2026-12-17-微信-张三.txt")
	if _, err := os.Stat(archived); err != nil {
		t.Errorf("处理成功的收件箱文件应归档：%v", err)
	}
	if _, err := os.Stat(filepath.Join(inbox, "2026-12-18-微信-李四.txt")); err != nil {
		t.Error("别的日期的文件不应动")
	}
	shot := filepath.Join(inbox, "done", "2026-12-17", "2026-12-17-钉钉截图.png")
	if _, err := os.Stat(shot); err != nil {
		t.Errorf("截图列进日报后也应归档到 done/<日期>/：%v", err)
	}
	if _, err := os.Stat(filepath.Join(inbox, "2026-12-17-钉钉截图.png")); err == nil {
		t.Error("截图不应还留在收件箱根目录")
	}
	report, err := os.ReadFile(filepath.Join(reports, "2026-12-17.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{
		"- 等我：方瑶等我看 vela-kit#31 的评审意见 · vela开发群 · 方瑶 · [原消息](https://applink/vela/1) · [MyVitals/ihealth-vela-backend-kit#31](https://github.com/MyVitals/ihealth-vela-backend-kit/pull/31) OPEN",
		"- 周五统一发版 · vela开发群 · 包磊 · [原消息](https://applink/vela/2) · 话题 [发版](../发版)",
		"[原文](<" + archived + ">)",
		"待人工转文字：[2026-12-17-钉钉截图.png](<" + shot + ">)", // 链到归档后的位置
		"「MyVitals项目群」当天 1 条全是机器人消息，未抽取",
	} {
		if !strings.Contains(string(report), w) {
			t.Errorf("日报缺：%s\n---- 实际：\n%s", w, report)
		}
	}
	if _, err := os.Stat(filepath.Join(reports, "README.md")); err != nil {
		t.Error("应建日报目录 README")
	}
	if strings.Contains(string(report), "有评审意见了") {
		t.Error("日报不应含聊天原文")
	}

	// 入图：kg_search 能搜到；kg_who 的「提到他的」里有聊天条目；本人不建边
	q := query.Q{DB: st.DB}
	if got, _ := q.Search("统一发版", "", "", 10); !strings.Contains(got, "[chatitem] chat:2026-12-17:") {
		t.Errorf("kg_search 应搜到聊天条目：%s", got)
	}
	if got, _ := q.Search("统一发版", "chatitem", "chats-", 10); !strings.Contains(got, "chats-2026-12-17") {
		t.Errorf("按 kind / 来源前缀筛：%s", got)
	}
	who, err := q.Who("包磊")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(who, "[chatitem] 【决策】周五统一发版") {
		t.Errorf("kg_who 应列出提到他的聊天条目：\n%s", who)
	}
	var n int
	st.DB.QueryRow(`SELECT COUNT(*) FROM edges WHERE repo = 'chats-2026-12-17' AND dst = 'person:kaitao'`).Scan(&n)
	if n != 0 {
		t.Errorf("本人不应建「被提到」边：%d", n)
	}
	st.DB.QueryRow(`SELECT COUNT(*) FROM edges WHERE repo = 'chats-2026-12-17' AND dst = 'repo:vela-kit'`).Scan(&n)
	if n != 1 {
		t.Errorf("条目应连到仓：%d", n)
	}
	st.DB.QueryRow(`SELECT COUNT(*) FROM nodes WHERE repo = 'chats-2026-12-17'`).Scan(&n)
	if n != 3 {
		t.Errorf("节点数：%d", n)
	}

	// 重跑同一天：全走缓存（新 Runner 从文件读缓存），已归档的收件箱仍读到，整体替换后条数不变
	r2 := newRunner()
	res, err = r2.RunDay(context.Background(), "2026-12-17")
	if err != nil {
		t.Fatal(err)
	}
	if model.calls != 2 || res.Cached != 2 || res.InboxFiles != 1 || r2.Usage.Calls != 0 {
		t.Errorf("重跑应全命中缓存：calls=%d %+v", model.calls, res)
	}
	if rep2, _ := os.ReadFile(filepath.Join(reports, "2026-12-17.md")); !strings.Contains(string(rep2), "待人工转文字：[2026-12-17-钉钉截图.png](<"+shot+">)") {
		t.Errorf("重跑时已归档的截图仍要列进日报：\n%s", rep2)
	}
	st.DB.QueryRow(`SELECT COUNT(*) FROM nodes WHERE repo = 'chats-2026-12-17'`).Scan(&n)
	if n != 3 {
		t.Errorf("重跑后节点数应不变：%d", n)
	}

	// 失败路径：飞书读失败 + 模型失败都计入 Failed，失败的收件箱文件不归档
	os.WriteFile(filepath.Join(inbox, "2026-12-16-钉钉-王五.txt"), []byte("王五：上线了吗"), 0o644)
	fs.fail = map[string]bool{"oc_quiet": true}
	model.fail = "钉钉-王五"
	r3 := newRunner()
	res, err = r3.RunDay(context.Background(), "2026-12-16")
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 2 {
		t.Errorf("应记 2 个失败：%+v", res)
	}
	if _, err := os.Stat(filepath.Join(inbox, "2026-12-16-钉钉-王五.txt")); err != nil {
		t.Error("抽取失败的收件箱文件应留在原处等重试")
	}
	joined := strings.Join(res.Notes, "\n")
	if !strings.Contains(joined, "读飞书会话「安静的群」失败") || !strings.Contains(joined, "抽取失败「钉钉-王五」") {
		t.Errorf("失败要进备注：%s", joined)
	}
}

func TestRunnerPanicBecomesError(t *testing.T) {
	r := &Runner{Concurrency: 2}
	err := r.parallel(3, func(i int) {
		if i == 1 {
			panic("炸了")
		}
	})
	if err == nil || !strings.Contains(err.Error(), "炸了") {
		t.Errorf("goroutine panic 应转成错误：%v", err)
	}
}

func TestCacheKeyAndState(t *testing.T) {
	if CacheKey("m1", "李凯涛", "a") == CacheKey("m1", "李凯涛", "b") || CacheKey("m1", "李凯涛", "a") != CacheKey("m1", "李凯涛", "a") {
		t.Error("缓存键应按内容区分且稳定")
	}
	if CacheKey("claude-opus-5-5", "李凯涛", "a") == CacheKey("claude-sonnet-5", "李凯涛", "a") {
		t.Error("换模型后缓存键应不同，不复用旧模型的结果")
	}
	cp := filepath.Join(t.TempDir(), "cache.json")
	c := NewCache()
	c.Items["k"] = []Item{{Kind: "todo", Text: "x"}}
	c.Fails[FailKey("2026-12-17", "oc_1")] = 2
	if err := c.Save(cp); err != nil {
		t.Fatal(err)
	}
	if got := LoadCache(cp); len(got.Items["k"]) != 1 || got.Fails[FailKey("2026-12-17", "oc_1")] != 2 {
		t.Errorf("缓存条目与失败计数都要落盘：%+v", got)
	}
	os.WriteFile(cp, []byte(`{"abc":[{"kind":"todo","text":"旧格式"}]}`), 0o600)
	if got := LoadCache(cp); got.Items == nil || got.Fails == nil || len(got.Items) != 0 {
		t.Errorf("旧格式缓存应当空缓存读、map 不为 nil：%+v", got)
	}
	p := filepath.Join(t.TempDir(), "x", "state.json")
	if s, err := LoadState(p); err != nil || s.LastSuccess != "" {
		t.Fatalf("不存在的状态文件应返回空：%v %v", s, err)
	}
	if err := SaveState(p, State{LastSuccess: "2026-12-17"}); err != nil {
		t.Fatal(err)
	}
	if s, _ := LoadState(p); s.LastSuccess != "2026-12-17" {
		t.Error(s)
	}
}

// 收件箱：截图归档、「早于本次处理日期」提示不含截图与重名文件、重名提示改名后重跑。
func TestReadInboxImagesAndNotes(t *testing.T) {
	inbox := filepath.Join(t.TempDir(), "inbox")
	os.MkdirAll(filepath.Join(inbox, "done", "2026-12-15"), 0o755)
	write := func(rel, body string) { os.WriteFile(filepath.Join(inbox, rel), []byte(body), 0o644) }
	write("2026-12-17-截图.png", "\x89")
	write("2026-12-17-微信-张三.txt", "张三：今天上线")
	write("2026-12-15-旧截图.png", "\x89")  // 更早的截图：不提示补跑
	write("2026-12-15-微信-旧.txt", "旧的")   // 更早的文本：提示补跑
	write("2026-12-15-钉钉-重名.txt", "新粘的") // 与已归档重名
	write("done/2026-12-15/2026-12-15-钉钉-重名.txt", "已处理")
	write("2026-12-17-钉钉-重名今天.txt", "x")
	os.MkdirAll(filepath.Join(inbox, "done", "2026-12-17"), 0o755)
	write("done/2026-12-17/2026-12-17-钉钉-重名今天.txt", "已处理")

	r := &Runner{People: mustPeople(t), Extractor: &fakeModel{}, Store: nopStore{}, Loc: sh, InboxDir: inbox}
	res, err := r.RunDay(context.Background(), "2026-12-17")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(res.Notes, "\n")
	for _, w := range []string{
		"收件箱「2026-12-15-微信-旧.txt」归属 2026-12-15，早于本次处理日期",
		"收件箱「2026-12-15-钉钉-重名.txt」与已归档文件重名，改名后重跑",
		"收件箱「2026-12-17-钉钉-重名今天.txt」与已归档文件重名，改名后重跑",
	} {
		if !strings.Contains(joined, w) {
			t.Errorf("备注缺：%s\n---- 实际：\n%s", w, joined)
		}
	}
	for _, bad := range []string{"「2026-12-15-旧截图.png」归属", "「2026-12-15-钉钉-重名.txt」归属", "「2026-12-17-钉钉-重名今天.txt」归属"} {
		if strings.Contains(joined, bad) {
			t.Errorf("截图与重名文件不应提示用 -date 补：%s\n%s", bad, joined)
		}
	}
	if _, err := os.Stat(filepath.Join(inbox, "done", "2026-12-17", "2026-12-17-截图.png")); err != nil {
		t.Errorf("当天截图应归档：%v", err)
	}
	if _, err := os.Stat(filepath.Join(inbox, "2026-12-15-旧截图.png")); err != nil {
		t.Error("别的日期的截图不应动")
	}
	if b, _ := os.ReadFile(filepath.Join(inbox, "done", "2026-12-17", "2026-12-17-钉钉-重名今天.txt")); string(b) != "已处理" {
		t.Error("重名文件不得覆盖已归档文件")
	}
}

type nopStore struct{}

func (nopStore) Replace(string, []store.Node, []store.Edge) error { return nil }

// 同一「会话 × 日」连续失败 3 次后跳过：不再调用、不计 Failed（状态可推进）、日报备注；中途成功清零。
func TestPersistentFailureGivesUp(t *testing.T) {
	tmp := t.TempDir()
	inbox := filepath.Join(tmp, "inbox")
	os.MkdirAll(inbox, 0o755)
	os.WriteFile(filepath.Join(inbox, "2026-12-17-钉钉-坏.txt"), []byte("王五：上线了吗"), 0o644)
	fs := &fakeFeishu{
		metas: []ChatMeta{{ID: "oc_bad", Name: "坏群", Mode: "group"}, {ID: "oc_flaky", Name: "抖动群", Mode: "group"}, {ID: "oc_empty", Name: "空群", Mode: "group"}},
		msgs:  map[string][]Message{"oc_flaky": {{Time: at(10, 0), Sender: "方瑶", SenderType: "user", Content: "好了"}}},
		fail:  map[string]bool{"oc_bad": true, "oc_flaky": true, "oc_empty": true},
	}
	model := &fakeModel{fail: "钉钉-坏"}
	cachePath := filepath.Join(tmp, "cache.json")
	reports := filepath.Join(tmp, "rep")
	run := func() *DayResult {
		r := &Runner{People: mustPeople(t), Feishu: fs, Extractor: model, Store: nopStore{}, Loc: sh,
			InboxDir: inbox, ReportDir: reports, CachePath: cachePath}
		res, err := r.RunDay(context.Background(), "2026-12-17")
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	// 第 1 次：四个都失败
	if res := run(); res.Failed != 4 || res.GaveUp != 0 {
		t.Fatalf("第 1 次应 4 个失败：%+v", res)
	}
	// 抖动群（有消息、抽取成功）与空群（当天无消息）恢复：走完全程就清零
	delete(fs.fail, "oc_flaky")
	delete(fs.fail, "oc_empty")
	if res := run(); res.Failed != 2 || res.GaveUp != 0 {
		t.Fatalf("第 2 次应 2 个失败：%+v", res)
	}
	for _, id := range []string{"oc_flaky", "oc_empty"} {
		if n := LoadCache(cachePath).Fails[FailKey("2026-12-17", id)]; n != 0 {
			t.Errorf("%s 成功后失败计数应清零：%d", id, n)
		}
	}
	if res := run(); res.Failed != 2 || res.GaveUp != 0 {
		t.Fatalf("第 3 次应 2 个失败：%+v", res)
	}
	calls := model.calls
	asked := len(fs.asked)
	res := run() // 第 4 次：坏群与坏文件都已连续失败 3 次
	if res.Failed != 0 || res.GaveUp != 2 {
		t.Fatalf("到上限后应跳过、不计失败：%+v", res)
	}
	if model.calls != calls {
		t.Errorf("跳过的会话不应再调模型（花钱）：%d → %d", calls, model.calls)
	}
	for _, id := range fs.asked[asked:] {
		if id == "oc_bad" {
			t.Error("跳过的飞书会话不应再读")
		}
	}
	report, _ := os.ReadFile(filepath.Join(reports, "2026-12-17.md"))
	for _, w := range []string{"「坏群」连续失败 3 次已跳过", "「2026-12-17-钉钉-坏.txt」连续失败 3 次已跳过"} {
		if !strings.Contains(string(report), w) {
			t.Errorf("日报备注缺：%s\n%s", w, report)
		}
	}
	if _, err := os.Stat(filepath.Join(inbox, "2026-12-17-钉钉-坏.txt")); err != nil {
		t.Error("跳过的收件箱文件留在原处")
	}
	// 别的日期不受影响
	if n := LoadCache(cachePath).Fails[FailKey("2026-12-18", "oc_bad")]; n != 0 {
		t.Errorf("失败计数按日区分：%d", n)
	}
}
