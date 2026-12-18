package today

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/kaitao94/work-kg/people"
	"github.com/kaitao94/work-kg/sessions"
)

func testResolver() *RepoResolver {
	return NewRepoResolver([]people.Repo{
		{ID: "v5-console", GitHub: "MyVitals/ihealth-myvitals-console"},
		{ID: "vela-web", GitHub: "MyVitals/ihealth-vela-web", Dir: "/x/5.0-vela/ihealth-vela-web"},
		{ID: "v5-ai-chat", GitHub: "MyVitals/ihealth-myvtals50-ai-chat"},
		{ID: "vela-ai-chat", GitHub: "MyVitals/ihealth-vela-backend-ai-chat"},
	}, []string{"MyVitals/MyVitals5.0-web"})
}

func TestRepoResolverCanon(t *testing.T) {
	r := testResolver()
	cases := map[string]string{
		"MyVitals/ihealth-myvitals-console": "myvitals/ihealth-myvitals-console",
		"ihealth-myvitals-console":          "myvitals/ihealth-myvitals-console",
		"v5-console":                        "myvitals/ihealth-myvitals-console", // people.yaml id
		"console":                           "myvitals/ihealth-myvitals-console", // 唯一后缀
		"5.0-web":                           "myvitals/myvitals5.0-web",          // 运行时见到的仓 + 唯一后缀
		"MyVitals5.0-web":                   "myvitals/myvitals5.0-web",
		"ai-chat":                           "ai-chat", // 两个仓都以 ai-chat 结尾：不猜
		"web":                               "web",     // 太短不做后缀匹配
		"other/unknown":                     "other/unknown",
	}
	for in, want := range cases {
		if got := r.Canon(in); got != want {
			t.Errorf("Canon(%q) = %q，want %q", in, got, want)
		}
	}
}

func TestPRRefsAndChatRef(t *testing.T) {
	r := testResolver()
	got := PRRefs("方瑶已对 MyVitals5.0-web#37、ihealth-myvitals-console#779 给了意见；见 PR#305 与 https://github.com/MyVitals/ihealth-vela-web/pull/48", r)
	want := "[myvitals/ihealth-vela-web#48 myvitals/myvitals5.0-web#37 myvitals/ihealth-myvitals-console#779]"
	if fmt.Sprint(got) != want {
		t.Errorf("PRRefs：\n got %v\nwant %s", got, want)
	}
	if k := ChatRef("https://applink.feishu.cn/client/chat/open?openChatId=oc_1&position=78"); k != "msg:oc_1:78" {
		t.Errorf("ChatRef：%q", k)
	}
	if k := ChatRef("https://applink.feishu.cn/client/chat/open?openChatId=oc_1"); k != "" {
		t.Errorf("没有 position 不算同一条消息：%q", k)
	}
}

func TestMergeCandidates(t *testing.T) {
	cs := []Candidate{
		{Key: "c1", Source: SrcPR, Kind: KindPRFeedback, Title: "ihealth-myvitals-console#779 有 1 条新反馈待我看", Days: -1,
			Links: []Link{{"ihealth-myvitals-console#779", "https://github.com/MyVitals/ihealth-myvitals-console/pull/779"}}},
		{Key: "c2", Source: SrcChat, Kind: KindWaiting, Title: "方瑶已对 console#779 给出评审意见", Who: []string{"方瑶"},
			Waiting: true, Days: 1, Since: "2026-12-17", FollowUp: "看起来回过了",
			Links: []Link{{"原消息", "https://applink.feishu.cn/client/chat/open?openChatId=oc_g&position=78"}}},
		{Key: "c3", Source: SrcLedger, Kind: KindLedger, Title: "待用户定：MyVitals5.0-web#37 合不合", Decision: true, Days: 3, Since: "2026-12-15",
			Links: []Link{{"台账.md:3", "/d/台账.md"}}}, // 看板上没有 5.0-web#37：不靠 PR 键和别的非 PR 候选合
		{Key: "c4", Source: SrcChat, Kind: KindTodo, Title: "我来回方瑶", Who: []string{"张家丽"}, Days: 2, Since: "2026-12-16",
			Links: []Link{{"原消息", "https://applink.feishu.cn/client/chat/open?openChatId=oc_g&position=78"}}}, // 同一条消息
		{Key: "c5", Source: SrcPR, Kind: KindPRConflict, Title: "MyVitalsConsoleDesign#56 有冲突待我解"},
		{Key: "c6", Source: SrcMemory, Kind: KindMemory, Title: "#305 待核", Decision: true}, // 只写 #N 不合
		{Key: "c7", Source: SrcSession, Kind: KindSession, Title: "PR#305 要跟进"},
		{Key: "c8", Source: SrcChat, Kind: KindTodo, Title: "ai-chat#330 和 console#779 都等我看"}, // 多个 PR：不挂、不桥接
		{Key: "c9", Source: SrcPR, Kind: KindPRFeedback, Title: "ihealth-myvtals50-ai-chat#330 有新反馈",
			Links: []Link{{"ihealth-myvtals50-ai-chat#330", "https://github.com/MyVitals/ihealth-myvtals50-ai-chat/pull/330"}}},
		{Key: "c10", Source: SrcLedger, Kind: KindLedger, Title: "待用户：MyVitals5.0-web#37 发版"},    // 与 c3 同 PR，但都不是 PR 来源
		{Key: "c11", Source: SrcChat, Kind: KindTodo, Title: "console#779 和 v5-ai-chat#330 都要合"}, // 两个 PR 都在看板上：哪个都不挂
	}
	got := MergeCandidates(cs, testResolver())
	var keys []string
	for _, c := range got {
		keys = append(keys, c.Key)
	}
	if strings.Join(keys, ",") != "c2,c3,c5,c6,c7,c8,c9,c10,c11" {
		t.Fatalf("c1/c4 应并进等我回复 c2，c8 提到两个 PR 不挂，c9 与 c1 不合：%v", keys)
	}
	m := got[0]
	if fmt.Sprint(m.Sources) != "[聊天 PR]" || len(m.Also) != 2 {
		t.Errorf("来源 / 另见：%v %v", m.Sources, m.Also)
	}
	if fmt.Sprint(m.Who) != "[方瑶 张家丽]" || len(m.Links) != 2 {
		t.Errorf("人与链接取并集（同一链接不重复）：%v %v", m.Who, m.Links)
	}
	if m.Days != 2 || m.Since != "2026-12-16" {
		t.Errorf("等待天数取最大：%d %s", m.Days, m.Since)
	}
	if m.FollowUp != "" {
		t.Errorf("PR 还有新反馈，不能整条标已处理：%q", m.FollowUp)
	}
	if !m.Waiting || m.Title != cs[1].Title {
		t.Errorf("主条目应是聊天里的等我回复：%+v", m)
	}
	// 输入不被改写
	if len(cs[1].Who) != 1 || cs[1].Sources != nil {
		t.Errorf("不应改写调用方的切片：%+v", cs[1])
	}
}

// PR 看板候选之间永不合并：同一条消息拆出的两条各挂一个 PR 也不能把两个 PR 桥成一组；
// 同一 PR 键对应两个看板候选时，聊天不知道挂哪个，就都不挂。
func TestMergeCandidates_NeverBridgesPRs(t *testing.T) {
	msg := "https://applink.feishu.cn/client/chat/open?openChatId=oc_g&position=9"
	cs := []Candidate{
		{Key: "p1", Source: SrcPR, Title: "ihealth-myvtals50-ai-chat#330 有新反馈"},
		{Key: "p2", Source: SrcPR, Title: "ihealth-myvitals-console#779 有新反馈"},
		{Key: "a", Source: SrcChat, Title: "等我看 v5-ai-chat#330", Links: []Link{{"原消息", msg}}},
		{Key: "b", Source: SrcChat, Title: "console#779 也看下", Links: []Link{{"原消息", msg}}},
	}
	got := MergeCandidates(cs, testResolver())
	var keys []string
	for _, c := range got {
		keys = append(keys, c.Key)
	}
	if strings.Join(keys, ",") != "p1,p2" || len(got[0].Also) != 2 || len(got[1].Also) != 0 {
		t.Errorf("两个 PR 不能被同一条消息桥成一组：%v %+v", keys, got)
	}

	cs = []Candidate{
		{Key: "p3", Source: SrcPR, Kind: KindPRConflict, Title: "ihealth-myvitals-console#779 有冲突"},
		{Key: "p4", Source: SrcPR, Kind: KindPRFeedback, Title: "ihealth-myvitals-console#779 有新反馈"},
		{Key: "c", Source: SrcChat, Title: "等我看 console#779"},
	}
	got = MergeCandidates(cs, testResolver())
	if len(got) != 3 {
		t.Errorf("同 PR 的两条看板候选不合，聊天也不挂：%+v", got)
	}
}

func TestMergeCandidates_PrimaryPrefersTodoOverDecision(t *testing.T) {
	cs := []Candidate{
		{Key: "a", Source: SrcLedger, Title: "待用户定：console#779", Decision: true},
		{Key: "b", Source: SrcPR, Kind: KindPRFeedback, Title: "ihealth-myvitals-console#779 有新反馈"},
	}
	got := MergeCandidates(cs, testResolver())
	if len(got) != 1 || got[0].Key != "b" || got[0].Decision || fmt.Sprint(got[0].Also) != "[台账：待用户定：console#779]" {
		t.Errorf("等我拍板与待办重复时留在其余待办：%+v", got)
	}
}

func TestMakeLayout_EachCandidateInOneSection(t *testing.T) {
	cs := []Candidate{
		{Key: "w1", Waiting: true, Days: 2, Who: []string{"方瑶"}},
		{Key: "w2", Waiting: true, Days: 1, Who: []string{"赵雨蕾"}},
		{Key: "t1", Source: SrcPR},
		{Key: "d1", Source: SrcLedger, Decision: true},
	}
	l := MakeLayout(cs, []Pick{{ID: "w2"}, {ID: "d1"}})
	if len(l.Waiting) != 1 || l.Waiting[0].Key != "w1" || len(l.WaitingInTop) != 1 || len(l.Top) != 2 {
		t.Errorf("进了建议先做的不再列在别人在等我：%+v", l)
	}
	if len(l.Decide[SrcLedger]) != 0 || len(l.Todo[SrcPR]) != 1 {
		t.Errorf("进了建议先做的不再列在等我拍板：%+v", l)
	}
	md, _ := Render(Report{Date: "2026-12-18", Cands: cs, Top: []Pick{{ID: "w2", Why: "w", Next: "n"}}})
	if !strings.Contains(md, "- 另有 1 件已列进「建议先做」：赵雨蕾 在等") || !strings.Contains(md, "- 别人在等你 2 件") {
		t.Errorf("第 1 节指向建议先做、总数仍算上：\n%s", md)
	}
	if strings.Count(md, "赵雨蕾 等你") != 0 {
		t.Errorf("不应重复列：\n%s", md)
	}
}

func TestSessionFreshness(t *testing.T) {
	e := sessions.CacheEntry{Size: 100, Mtime: 50}
	cases := []struct {
		cached, inGraph bool
		size, mtime     int64
		want            string
	}{
		{true, true, 100, 50, SessFresh},
		{true, true, 120, 60, SessChanged},
		{true, true, 100, 60, SessChanged}, // 大小相同、mtime 变了也算变（与 kg sessions 缓存口径一致）
		{false, true, 100, 50, SessNever},
		{true, false, 100, 50, SessNever}, // 缓存有、图里没有（写图失败）：当没抽
	}
	for _, c := range cases {
		if got := SessionFreshness(e, c.cached, c.inGraph, c.size, c.mtime); got != c.want {
			t.Errorf("%+v → %s，want %s", c, got, c.want)
		}
	}
}

func TestRun_MergesSamePRAcrossSources(t *testing.T) {
	r, fc, _, _ := newFlowRunner(t, nil)
	fc.items[0].Text = "方瑶等我看 console#779 的评审"
	res, err := r.Run(context.Background(), "2026-12-18")
	if err != nil {
		t.Fatal(err)
	}
	md := res.Markdown
	if strings.Count(md, "有 1 条新反馈待我看") != 1 || strings.Count(md, "方瑶等我看 console#779") != 1 || !strings.Contains(md, "同一件事还见于：PR：console#779 有 1 条新反馈待我看") {
		t.Errorf("聊天等我回复与 PR 看板的 #779 应合成一条：\n%s", md)
	}
	if !strings.Contains(md, "跨来源合并掉 1 条重复") {
		t.Errorf("排序状态里写合并了几条：\n%s", md)
	}
}

func TestRender_JSONSummary(t *testing.T) {
	cs := []Candidate{
		{Key: "w1", Waiting: true, Days: 2, Who: []string{"方瑶"}},
		{Key: "w2", Waiting: true, Days: 1, Who: []string{"赵雨蕾"}},
		{Key: "w3", Waiting: true, Days: 1, Who: []string{"张家丽", "刘硕"}},
		{Key: "t1", Source: SrcPR},
		{Key: "d1", Source: SrcLedger, Decision: true},
	}
	_, js := Render(Report{Date: "2026-12-18", Cands: cs, Top: []Pick{{ID: "w1"}, {ID: "w3"}},
		Progress:  &Progress{Repos: []RepoProgress{{Repo: "a", Commits: []Commit{{"h", "s"}, {"h2", "s2"}}}}},
		NewPeople: []PersonStat{{Name: "王如明"}}})
	var jr JSONReport
	if err := json.Unmarshal(js, &jr); err != nil {
		t.Fatal(err)
	}
	s := jr.Summary
	if s.WaitingTotal != 3 || fmt.Sprint(s.WaitingInTop) != "[方瑶 张家丽、刘硕]" {
		t.Errorf("等我总件数含已进建议先做的，人名按建议先做顺序：%+v", s)
	}
	want := map[string]int{SecWaiting: 3, SecTop: 2, SecTodo: 1, SecDecide: 1, SecProgress: 2, SecPeople: 1, SecClosed: 0}
	if fmt.Sprint(s.Counts) != fmt.Sprint(want) {
		t.Errorf("各节条数：%v，want %v", s.Counts, want)
	}
	// 空清单：waiting_in_top 是 [] 不是 null
	_, js = Render(Report{Date: "2026-12-18"})
	if !strings.Contains(string(js), `"waiting_in_top": []`) || !strings.Contains(string(js), `"waiting_total": 0`) {
		t.Errorf("空态 summary：%s", js)
	}
}
