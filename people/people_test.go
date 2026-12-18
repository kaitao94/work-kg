package people

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/kaitao94/work-kg/store"
)

const sample = `
me: kaitao
people:
  - id: kaitao
    name: 李凯涛
    aliases: [kaitao.li-iHealth]
    github: [kaitao94]
    reach: [feishu]
  - id: baolei
    name: 包磊
    role: 部门总经理
    confidence: 确认
    aliases: [Lei Bao, Bao Lei-iHealth CN]
    github: [BaoLei9an, iHealthBaoLei]
    reach: [feishu, wechat]
  - id: yulei
    name: 赵雨蕾
    aliases: [雨蕾, yy]
    reports_to: baolei
    reach: [feishu]
    products: [{product: v5a, as: console}]
tools:
  - {id: feishu, name: 飞书, access: 自动}
  - {id: wechat, name: 微信, access: 无接口}
products:
  - {id: v5a, name: 5.0 A 版, status: 已上线}
repos:
  - {id: v5-console, github: MyVitals/ihealth-myvitals-console, product: v5a}
channels:
  - {id: g1, name: 后端群, tool: feishu, members: [kaitao, yulei]}
accounts:
  - {id: aws, name: AWS 个人, tool: feishu, owner: kaitao, read: 自动, write: 先确认, envs: [test]}
envs:
  - {id: test, name: 测试服, product: v5a}
howtos:
  - {id: sql, name: 正式库执行 SQL, steps: [打包, 转交], people: [yulei], tools: [feishu]}
`

func mustParse(t *testing.T, s string) *File {
	t.Helper()
	f, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func hasEdge(es []store.Edge, src, dst, kind string) *store.Edge {
	for i := range es {
		if es[i].Src == src && es[i].Dst == dst && es[i].Kind == kind {
			return &es[i]
		}
	}
	return nil
}

func TestBuild_EdgesAndPreferredChannel(t *testing.T) {
	nodes, edges, err := Build(mustParse(t, sample))
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 11 {
		t.Errorf("nodes = %d, want 11", len(nodes))
	}
	if e := hasEdge(edges, "person:baolei", "tool:feishu", "REACH_VIA"); e == nil || e.Evidence != "首选" {
		t.Errorf("baolei 首选渠道应为飞书, got %+v", e)
	}
	if e := hasEdge(edges, "person:baolei", "tool:wechat", "REACH_VIA"); e == nil || e.Evidence != "备用" {
		t.Errorf("baolei 微信应为备用, got %+v", e)
	}
	for _, want := range [][3]string{
		{"person:yulei", "person:baolei", "REPORTS_TO"},
		{"person:yulei", "product:v5a", "ROLE_IN"},
		{"person:yulei", "channel:g1", "MEMBER_OF"},
		{"person:kaitao", "account:aws", "OWNS"},
		{"account:aws", "env:test", "ACCESS"},
		{"repo:v5-console", "product:v5a", "PART_OF"},
		{"howto:sql", "person:yulei", "INVOLVES"},
		{"person:baolei", "alias:baolei9an", "ALIAS"},
		{"person:baolei", "alias:leibao", "ALIAS"}, // 空格被去掉、大小写归一
	} {
		if hasEdge(edges, want[0], want[1], want[2]) == nil {
			t.Errorf("缺边 %v", want)
		}
	}
}

func TestBuild_RejectsBadRefs(t *testing.T) {
	bad := strings.Replace(sample, "reports_to: baolei", "reports_to: baolie", 1)
	bad = strings.Replace(bad, "members: [kaitao, yulei]", "members: [kaitao, nobody]", 1)
	_, _, err := Build(mustParse(t, bad))
	if err == nil {
		t.Fatal("拼错的 id 应报错")
	}
	for _, want := range []string{"person:baolie", "person:nobody"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("错误里应点名 %s: %v", want, err)
		}
	}
	clash := strings.Replace(sample, "aliases: [雨蕾, yy]", "aliases: [雨蕾, yy, Lei Bao]", 1)
	if _, _, err := Build(mustParse(t, clash)); err == nil || !strings.Contains(err.Error(), "别名「Lei Bao」同时属于") {
		t.Errorf("两人共用别名应报错: %v", err)
	}
	two := strings.Replace(sample, "products: [{product: v5a, as: console}]", "products: [{product: v5a, as: console}, {product: v5a, as: 评审}]", 1)
	if _, es, err := Build(mustParse(t, two)); err != nil {
		t.Fatal(err)
	} else if e := hasEdge(es, "person:yulei", "product:v5a", "ROLE_IN"); e == nil || e.Evidence != "console、评审" {
		t.Errorf("同产品线多角色应合并: %+v", e)
	}
	dup := sample + "  - {id: sql, name: 重复}\n"
	if _, _, err := Build(mustParse(t, dup)); err == nil || !strings.Contains(err.Error(), "重复 id howto:sql") {
		t.Errorf("重复 id 应报错: %v", err)
	}
}

func TestParse_UnknownFieldRejected(t *testing.T) {
	if _, err := Parse([]byte("people:\n  - id: a\n    nmae: 拼错\n")); err == nil {
		t.Fatal("拼错的键名应报错，不能静默丢数据")
	}
}

func TestParseGitLog(t *testing.T) {
	out := "李凯涛\ta@x.com\t2026-12-10\n李凯涛\ta@x.com\t2026-11-01\nfang\tf@x.com\t2026-12-01\n\n"
	got := ParseGitLog(out)
	if g := got["李凯涛\ta@x.com"]; g == nil || g.N != 2 || g.Latest != "2026-12-10" {
		t.Errorf("李凯涛 = %+v", g)
	}
	if len(got) != 2 {
		t.Errorf("len = %d", len(got))
	}
}

func TestParsePRs_SelfAndRepeatReviewsNotCounted(t *testing.T) {
	js := `[
	 {"number":12,"author":{"login":"a"},"reviews":[{"author":{"login":"b"}},{"author":{"login":"b"}},{"author":{"login":"a"}}]},
	 {"number":7,"author":{"login":"b"},"reviews":[{"author":{"login":"a"}}]}
	]`
	au, rv, err := ParsePRs([]byte(js))
	if err != nil {
		t.Fatal(err)
	}
	if au["a"].N != 1 || au["b"].N != 1 {
		t.Errorf("authored = a:%d b:%d", au["a"].N, au["b"].N)
	}
	if rv["b"].N != 1 || rv["b"].Latest != "#12" {
		t.Errorf("b 同一 PR 评两次只算一次: %+v", rv["b"])
	}
	if rv["a"].N != 1 || rv["a"].Latest != "#7" {
		t.Errorf("a 评自己的 #12 不算: %+v", rv["a"])
	}
}

// fakeRun 按命令名返回预置输出。
func fakeRun(outs map[string]string) Runner {
	return func(_ context.Context, name string, args ...string) ([]byte, error) {
		key := name
		if name == "feishu-gw" {
			key += " " + args[len(args)-1]
		}
		o, ok := outs[key]
		if !ok {
			return nil, fmt.Errorf("unexpected %s %v", name, args)
		}
		return []byte(o), nil
	}
}

func TestCollect_MergesIdentitiesAndReportsUnknown(t *testing.T) {
	f := mustParse(t, sample)
	f.Repos[0].Dir = "/repo"
	f.Ignore = []string{"TestMac"}
	run := fakeRun(map[string]string{
		"git": "李凯涛\tk@x.com\t2026-12-01\nkaitao.li-iHealth\tk2@x.com\t2026-12-05\nLei Bao\tlb@x.com\t2026-10-01\n" +
			"陌生人\tstranger@x.com\t2026-09-01\ndependabot[bot]\tbot@x.com\t2026-09-01\nTestMac\tt@x.com\t2026-09-01\n",
		"gh": `[{"number":5,"author":{"login":"kaitao94"},"reviews":[{"author":{"login":"BaoLei9an"}},{"author":{"login":"app/copilot"}}]}]`,
	})
	edges, rep := Collect(context.Background(), f, CollectOptions{Run: run})
	if e := hasEdge(edges, "person:kaitao", "repo:v5-console", "COMMITS"); e == nil || !strings.HasPrefix(e.Evidence, "近一年 2 次提交，最近 2026-12-05") {
		t.Errorf("中英文两个作者名应合并到一人并取最近日期: %+v", e)
	}
	if e := hasEdge(edges, "person:baolei", "repo:v5-console", "REVIEWS"); e == nil || !strings.Contains(e.Evidence, "#5") {
		t.Errorf("包磊评审 #5: %+v", e)
	}
	if rep.Unmatched["陌生人 <stranger@x.com>"] != 1 {
		t.Errorf("对不上的作者应报出来: %v", rep.Unmatched)
	}
	if len(rep.Unmatched) != 1 {
		t.Errorf("机器人（[bot]、app/）与 ignore 名单都不该报，只剩陌生人: %v", rep.Unmatched)
	}
	for _, e := range edges {
		if strings.Contains(e.Src, "ignored") {
			t.Errorf("ignore 名单不能变成人: %+v", e)
		}
	}
}

func TestCollect_FeishuOnlyUniqueHit(t *testing.T) {
	f := mustParse(t, sample)
	f.Repos = nil
	f.People = append(f.People, Person{ID: "tommy", Name: "Tommy Huang"}) // 非中文名不查：fakeRun 遇到会报 unexpected
	run := fakeRun(map[string]string{
		"feishu-gw --query=李凯涛": `{"count":1,"users":[{"open_id":"ou_1"}]}`,
		"feishu-gw --query=包磊":  `{"count":2,"users":[{"open_id":"ou_2"},{"open_id":"ou_3"}]}`,
		"feishu-gw --query=赵雨蕾": `{"count":0,"users":[]}`,
	})
	edges, rep := Collect(context.Background(), f, CollectOptions{Run: run, Feishu: true})
	if rep.Feishu["kaitao"] != "ou_1" || hasEdge(edges, "person:kaitao", "tool:feishu", "IDENTITY") == nil {
		t.Errorf("唯一命中应收: %v", rep.Feishu)
	}
	if _, ok := rep.Feishu["baolei"]; ok {
		t.Error("重名不能收，会发错人")
	}
	if len(rep.Problems) != 2 {
		t.Errorf("重名与查不到都应报问题: %v", rep.Problems)
	}
	f.Tools = f.Tools[1:] // 去掉 feishu 工具
	edges, rep = Collect(context.Background(), f, CollectOptions{Run: run, Feishu: true})
	if len(edges) != 0 || len(rep.Problems) != 1 {
		t.Errorf("没有 feishu 工具时应跳过并报一条问题: edges=%d problems=%v", len(edges), rep.Problems)
	}
}

func TestMentionTerms(t *testing.T) {
	terms := MentionTerms(mustParse(t, sample))
	if _, ok := terms["kaitao"]; ok {
		t.Error("本人不建提到边")
	}
	got := strings.Join(terms["yulei"], ",")
	if got != "赵雨蕾,雨蕾" {
		t.Errorf("yulei terms = %s（yy 太短应跳过）", got)
	}
	if !strings.Contains(strings.Join(terms["baolei"], ","), "Bao Lei-iHealth CN") {
		t.Errorf("长英文别名应保留: %v", terms["baolei"])
	}
}
