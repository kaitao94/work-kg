package today

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kaitao94/work-kg/chats"
)

var sh = time.FixedZone("CST", 8*3600)

func day(s string) time.Time {
	t, err := time.ParseInLocation(DateLayout, s, sh)
	if err != nil {
		panic(err)
	}
	return t
}

// 节点正文由 chats.NodeText 拼出：用它造输入，钉住两边的格式契约（chats 改了格式这里会红）。
func TestParseChatNode_RoundTripWithChatsBuild(t *testing.T) {
	conv := &chats.Conv{Key: "oc_abc", Name: "vela开发群", Kind: "飞书群", Date: "2026-12-17"}
	e := chats.Entry{
		Item: chats.Item{Kind: "todo", Text: "我来改 #31 的接口", Owner: "我", Refs: []string{"vela-kit#31", "接口"}},
		Conv: conv, Seq: 2, Time: "2026-12-17 10:00",
		Link:   "https://applink.feishu.cn/client/chat/open?openChatId=oc_abc123&position=7",
		Others: []string{"方瑶", "张家丽"},
	}
	nodes, _ := chats.Build("2026-12-17", []chats.Entry{e})
	it := ParseChatNode(nodes[0].ID, nodes[0].Text)
	if it.Kind != "todo" || it.Text != "我来改 #31 的接口" || it.Owner != "我" {
		t.Errorf("类型 / 正文 / 谁做：%+v", it)
	}
	if it.Date != "2026-12-17" || it.ConvHash != chats.Hash8("oc_abc") {
		t.Errorf("日期 / 会话哈希：%+v", it)
	}
	if it.Conv != "vela开发群" || it.ConvKind != "飞书群" || it.Time != "2026-12-17 10:00" {
		t.Errorf("会话 / 时间：%+v", it)
	}
	if fmt.Sprint(it.People) != "[方瑶 张家丽]" || fmt.Sprint(it.Refs) != "[vela-kit#31 接口]" {
		t.Errorf("相关人 / 关联：%v %v", it.People, it.Refs)
	}
	if it.Link != e.Link || it.ChatID != "oc_abc123" {
		t.Errorf("链接 / chat_id：%q %q", it.Link, it.ChatID)
	}
	// 等我回复：没有谁做；单聊
	w := ParseChatNode("chat:2026-12-16:aaaa0000:0", "【等我回复】赵雨蕾等我确认字段｜会话：赵雨蕾（飞书单聊）｜时间：2026-12-16 16:11")
	if w.Kind != "waiting" || w.Owner != "" || w.ConvKind != "飞书单聊" || w.People != nil {
		t.Errorf("等我回复解析：%+v", w)
	}
}

func TestDedupeChat_KeepsEarliestSameConvSimilar(t *testing.T) {
	items := []ChatItem{
		{ID: "b", Date: "2026-12-17", ConvHash: "h1", Kind: "waiting", Text: "方瑶等我看 console#779 的评审意见"},
		{ID: "a", Date: "2026-12-16", ConvHash: "h1", Kind: "waiting", Text: "方瑶等我查看 console#779 评审意见"},
		{ID: "c", Date: "2026-12-17", ConvHash: "h2", Kind: "waiting", Text: "方瑶等我看 console#779 的评审意见"}, // 另一个会话
		{ID: "d", Date: "2026-12-17", ConvHash: "h1", Kind: "todo", Text: "方瑶等我看 console#779 的评审意见"},    // 类型不同
		{ID: "e", Date: "2026-12-17", ConvHash: "h1", Kind: "waiting", Text: "雨蕾等我确认卡包字段"},
	}
	got := DedupeChat(items)
	var ids []string
	for _, it := range got {
		ids = append(ids, it.ID)
	}
	if strings.Join(ids, ",") != "a,c,d,e" {
		t.Errorf("去重后应保留最早的 a，不跨会话 / 不跨类型合并：%v", ids)
	}
}

func TestMarkFollowUp(t *testing.T) {
	items := []ChatItem{
		{ID: "w", Date: "2026-12-16", ConvHash: "h1", Kind: "waiting", Text: "雨蕾等我确认 card_list_full 卡包字段是否够用"},
		{ID: "s", Date: "2026-12-16", ConvHash: "h1", Kind: "conclusion", Text: "card_list_full 卡包字段够用，确认"},  // 同一天不算
		{ID: "o", Date: "2026-12-17", ConvHash: "h2", Kind: "conclusion", Text: "card_list_full 卡包字段够用，已确认"}, // 别的会话不算
		{ID: "t", Date: "2026-12-16", ConvHash: "h1", Kind: "todo", Text: "我去处理 PR", Refs: []string{"vela-kit#31"}},
		{ID: "l", Date: "2026-12-17", ConvHash: "h1", Kind: "decision", Text: "合并完成", Refs: []string{"vela-kit#31"}},
	}
	got := MarkFollowUp(items)
	if got[0].FollowUp != "" {
		t.Errorf("同一天 / 别的会话的结论不应标已处理：%q", got[0].FollowUp)
	}
	if !strings.Contains(got[3].FollowUp, "合并完成") {
		t.Errorf("共享 PR 引用的后续决策应标已处理：%q", got[3].FollowUp)
	}
	items = append(items, ChatItem{ID: "x", Date: "2026-12-17", ConvHash: "h1", Kind: "conclusion", Text: "雨蕾确认 card_list_full 卡包字段够用"})
	if got := MarkFollowUp(items); !strings.Contains(got[0].FollowUp, "2026-12-17") {
		t.Errorf("后一天同会话相似结论应标已处理：%q", got[0].FollowUp)
	}
	// 话题词相同不算共享对象
	if shareRef([]string{"社区推送"}, []string{"社区推送"}) {
		t.Error("话题词不应算共享引用")
	}
}

const boardText = `== 我开的 PR
  MyVitals/ihealth-vela-web #48  等评审  | chore: develop 合进 main
  MyVitals/ihealth-myvitals-console #779  有 1 条新反馈待我看  | fix(front): 升 vite
  MyVitals/MyVitalsConsoleDesign #56  有冲突，待我解  | feat(daily): 新增「日报」| 分组
  MyVitals/x #9  已批准，可合  | feat: x
  MyVitals/y #8  草稿  | wip
== 我审过的别人 PR
  MyVitals/ai-employee #25  已批准，等作者合  | fangyao-jiuan | 闭环 PR-L2
  MyVitals/ai-employee #24  已批准，等作者合（有冲突）  | fangyao-jiuan | 闭环 L3
  MyVitals/ai-employee #23  作者已更新（aaaa→bbbb），待我复核  | jialiabc | 修 bug
  MyVitals/ai-employee #22  查询失败：gh: boom  |  |
`

func TestParsePRBoardAndKind(t *testing.T) {
	prs := ParsePRBoard(boardText)
	if len(prs) != 9 {
		t.Fatalf("应解析 9 行，得到 %d：%+v", len(prs), prs)
	}
	if prs[2].Title != "feat(daily): 新增「日报」| 分组" || prs[2].Author != "" {
		t.Errorf("我开的 PR 标题里的 | 不应被当分隔：%+v", prs[2])
	}
	if prs[5].Author != "fangyao-jiuan" || prs[5].Title != "闭环 PR-L2" || prs[5].Section != "reviewed" {
		t.Errorf("审过的 PR 应拆出作者：%+v", prs[5])
	}
	var got []string
	for _, p := range prs {
		if k, _, ok := PRKind(p); ok {
			got = append(got, fmt.Sprintf("%d:%s", p.Num, k))
		}
	}
	want := "779:pr-feedback,56:pr-conflict,9:pr-merge,23:pr-review,22:pr-error"
	if strings.Join(got, ",") != want {
		t.Errorf("要我动手的：\n got %v\nwant %s", got, want)
	}
}

func TestParseReviewRequested_SkipsBots(t *testing.T) {
	js := `[{"author":{"login":"Copilot","is_bot":false,"type":"Bot"},"createdAt":"2026-08-14T06:05:28Z","number":30,"repository":{"nameWithOwner":"MyVitals/a"},"title":"[WIP]"},
	        {"author":{"login":"fangyao-jiuan","type":"User"},"createdAt":"2026-12-16T06:05:28Z","number":31,"repository":{"nameWithOwner":"MyVitals/b"},"title":"feat"}]`
	prs, err := ParseReviewRequested([]byte(js))
	if err != nil || len(prs) != 1 || prs[0].Num != 31 || prs[0].Created != "2026-12-16" || prs[0].Section != "requested" {
		t.Fatalf("应只留真人发起的 #31：%+v %v", prs, err)
	}
	// UTC 16:00 以后开的 PR 在上海已是次日；直接截前 10 位会差一天
	for in, want := range map[string]string{
		"2026-12-16T17:30:00Z":      "2026-12-17",
		"2026-12-16T15:59:59Z":      "2026-12-16",
		"2026-12-17T01:00:00+08:00": "2026-12-17",
		"2026-12-16":                "2026-12-16", // 解析不了退回截前 10 位
	} {
		if got := createdDay(in); got != want {
			t.Errorf("createdDay(%q) = %q，want %q", in, got, want)
		}
	}
}

func TestLineDate(t *testing.T) {
	today := day("2026-12-18")
	cases := map[string]string{
		"- 2026-12-17 存档：x":         "2026-12-17",
		"### 11-24 v0.9 已开 PR":      "2026-11-24",
		"12月4日 打包机":                 "2026-12-04",
		"2026年1月5日":                 "2026-01-05",
		"v0.0.24-test 部署":           "",
		"建议改 1-4 条":                 "",
		"- 12-30 的事":                "2026-12-30", // 晚于今天也不退回上一年，由调用方决定用不用
		"见 #305，13-45 不是日期":         "",
		"- 无日期 但有 0080 迁移":          "",
		"（12-16 封版）2026-12-17 主控复核": "2026-12-17", // 带年份的优先
	}
	for in, want := range cases {
		if got := LineDate(in, today); got != want {
			t.Errorf("LineDate(%q) = %q，want %q", in, got, want)
		}
	}
}

const ledgerText = `# 某功能 · 台账

## 授权
- 2026-11-01 表单确认方案：待用户定的老事

### 12-16 进度
- 等用户合 #24（旧段落，超出窗口）

### 12-17 主控
- 待用户定：推送 + 开 PR
- 待用户定：无
- 等用户的事：无（推送与开 PR 结尾一问）
- ✅ 待用户确认的已完成
- 待你确认的已合 main
  续行没有关键词
- 待用户：12-25 前定上线
- 行内 2026-12-25 待用户发版
- ~~待用户 删掉的~~
- 原待用户：已被后文取代
- （旧）待用户定：老事

### 12-25 计划（未来的标题日期不认）
- 等用户跑 deploy.sh

### 12-18 存档
- 等用户确认发版
- 等用户确认 12-16 那次发版

## 待用户定
- 选 A 还是 B
- 无
`

func TestParseLedger(t *testing.T) {
	path := "/x/dev-notes/某功能/台账.md"
	lines, stale := ParseLedger(path, ledgerText, day("2026-12-18"))
	if stale {
		t.Fatal("不应判过期")
	}
	var got []string
	for _, l := range lines {
		got = append(got, fmt.Sprintf("%d|%s|%s", l.Line, l.Date, l.Text))
	}
	want := []string{
		"10|2026-12-17|待用户定：推送 + 开 PR",
		"16|2026-12-17|待用户：12-25 前定上线",      // 行内短日期是截止日，不改分节
		"17|2026-12-17|行内 2026-12-25 待用户发版", // 行内全日期同理
		"23|2026-12-17|等用户跑 deploy.sh",      // 未来标题日期不认，沿用 12-17
		"26|2026-12-18|等用户确认发版",
		"27|2026-12-18|等用户确认 12-16 那次发版", // 行内的过去日期也不改分节（否则落到窗口外被丢）
		"30|2026-12-18|选 A 还是 B",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("台账待用户行：\n got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if lines[0].Topic != "某功能" || LedgerTopic("/x/运营分析智能体/台账-ai-employee.md") != "运营分析智能体/台账-ai-employee" {
		t.Errorf("话题名：%q", lines[0].Topic)
	}
	// 整份最新日期早于 14 天前：跳过并标过期
	if ls, st := ParseLedger(path, "### 11-20\n- 待用户定：老事\n", day("2026-12-18")); len(ls) != 0 || !st {
		t.Errorf("过期台账应跳过：%v %v", ls, st)
	}
	// 没有任何日期：不取（判不了新旧），也不算过期
	if ls, st := ParseLedger(path, "- 待用户定：没日期\n", day("2026-12-18")); len(ls) != 0 || st {
		t.Errorf("无日期台账：%v %v", ls, st)
	}
}

const memoryText = `## 用户与协作规约
- [诚实与依据](honesty.md) — 待办不该被收（不在在途节）

## 在途状态（带失效判据，过期即改）
- [个人议题资讯对接](personal.md) — 已合 release；剩日志核验、定上线日期通知雨蕾
- [Beta合规用户池](beta.md) — 11-13扩池已导入，次日核手机信息待做
- [推送payload v2](push.md) — 契约已定稿发版
- [SSE脱敏挂账](sse.md) - 方案A已拍板，待落码

## MyVitals 契约
- [PR须提组织仓](pr.md) — 待删 fork
`

func TestParseMemory(t *testing.T) {
	got := ParseMemory(memoryText)
	var titles []string
	for _, m := range got {
		titles = append(titles, m.Title+"@"+m.File)
	}
	if strings.Join(titles, ",") != "Beta合规用户池@beta.md,SSE脱敏挂账@sse.md" {
		t.Errorf("只取在途节里含「待」的：%v", titles)
	}
	if got[0].Line != 6 {
		t.Errorf("行号：%d", got[0].Line)
	}
	// MEMORY.md 注入时每行带「> 」前缀也要认
	quoted := "> ## 在途状态\n> - [甲](a.md) — 待核\n"
	if m := ParseMemory(quoted); len(m) != 1 || m[0].Title != "甲" {
		t.Errorf("带 > 前缀：%+v", m)
	}
}

func TestParseCommitsAndUncovered(t *testing.T) {
	cs := ParseCommits("abc1234\tfeat: x\n\ndef5678\tfix: y\nbad line\n")
	if len(cs) != 2 || cs[1].Hash != "def5678" || cs[1].Subject != "fix: y" {
		t.Errorf("ParseCommits：%+v", cs)
	}
	items := []SessItem{
		{ID: "1", Kind: "todo", Topic: "迁移", Line: 10},
		{ID: "2", Kind: "conclusion", Topic: "迁移", Line: 20}, // 覆盖 1
		{ID: "3", Kind: "todo", Topic: "部署", Line: 30},
		{ID: "4", Kind: "decision", Topic: "部署", Line: 25}, // 在待办之前，不覆盖
		{ID: "5", Kind: "todo", Topic: "", Line: 40},
		{ID: "6", Kind: "conclusion", Topic: "", Line: 50}, // 空话题不覆盖
	}
	var ids []string
	for _, it := range UncoveredTodos(items) {
		ids = append(ids, it.ID)
	}
	if strings.Join(ids, ",") != "3,5" {
		t.Errorf("未覆盖的待办：%v", ids)
	}
}

func TestSessionTitle(t *testing.T) {
	if got := SessionTitle("修 bug", "/p/-Users-x-MyVitals/a.jsonl"); got != "修 bug" {
		t.Error(got)
	}
	if got := SessionTitle("Background (from the session…", "/p/-Users-x-MyVitals/a.jsonl"); got != "会话@MyVitals" {
		t.Error(got)
	}
}
