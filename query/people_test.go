package query_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaitao94/work-kg/people"
	"github.com/kaitao94/work-kg/query"
	"github.com/kaitao94/work-kg/store"
)

const yml = `
me: kaitao
people:
  - {id: kaitao, name: 李凯涛, reach: [feishu]}
  - {id: baolei, name: 包磊, role: 部门总经理, confidence: 确认, github: [BaoLei9an], reach: [feishu, wechat]}
  - {id: jiali, name: 张家丽, role: 产品设计, confidence: 确认, aliases: [家丽], reports_to: baolei, reach: [feishu]}
tools:
  - {id: feishu, name: 飞书, access: 自动（feishu-gw）}
  - {id: wechat, name: 微信, access: 无接口，只能用户手动}
products:
  - {id: v5b, name: 5.0 B 版 Vela, status: 开发中}
repos:
  - {id: vela-kit, github: MyVitals/ihealth-vela-backend-kit, product: v5b}
accounts:
  - {id: aws, name: AWS 个人账号, tool: feishu, owner: kaitao, scope: 4.0/5.0 配置, read: 自动, write: 先与人确认}
howtos:
  - id: prod-sql
    name: 正式库执行 SQL
    steps: [写纯 DML, 打包执行单, 转交有权限的同事]
    people: [baolei]
    tools: [feishu]
`

func peopleFixture(t *testing.T) query.Q {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "kg.db"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := people.Parse([]byte(yml))
	if err != nil {
		t.Fatal(err)
	}
	nodes, edges, err := people.Build(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Replace("people", nodes, edges); err != nil {
		t.Fatal(err)
	}
	collect := []store.Edge{
		{Src: "person:baolei", Dst: "repo:vela-kit", Kind: "REVIEWS", Evidence: "评审 3 个 PR，最近 #9"},
		{Src: "person:jiali", Dst: "repo:vela-kit", Kind: "REVIEWS", Evidence: "评审 12 个 PR，最近 #20"},
	}
	if err := st.Replace("people-collect", nil, collect); err != nil {
		t.Fatal(err)
	}
	sess := []store.Node{{ID: "decision:s1:0", Kind: "decision", Name: "x", Repo: "sess:s1", File: "/s.jsonl", Line: 7, Text: "卡片文案交家丽定稿"}}
	if err := st.Replace("sess:s1", sess, nil); err != nil {
		t.Fatal(err)
	}
	me, err := people.Mentions(st.DB, f)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Replace("people-mentions", nil, me); err != nil {
		t.Fatal(err)
	}
	return query.Q{DB: st.DB}
}

func mustContain(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("输出缺「%s」：\n%s", w, got)
		}
	}
}

func TestWho_ByAliasShowsRoleChannelReportsAndMentions(t *testing.T) {
	q := peopleFixture(t)
	got, err := q.Who("家丽")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, got, "张家丽 [person]", "产品设计（确认）", "汇报给", "包磊 (person:baolei)",
		"沟通渠道", "飞书 (tool:feishu)  — 首选", "评审 PR（采集）", "评审 12 个 PR", "卡片文案交家丽定稿", "/s.jsonl:7")
}

func TestWho_GitHubLoginAndReverseEdges(t *testing.T) {
	q := peopleFixture(t)
	got, err := q.Who("baolei9an") // 登录名不分大小写
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, got, "包磊 [person]", "下属", "张家丽 (person:jiali)", "微信 (tool:wechat)  — 备用", "用到它的流程", "正式库执行 SQL")
}

func TestWho_RoleKeywordAndList(t *testing.T) {
	q := peopleFixture(t)
	got, _ := q.Who("产品")
	mustContain(t, got, "按角色", "找到 1 人", "张家丽 person:jiali")
	if strings.Contains(got, "person:baolei") {
		t.Errorf("角色不含「产品」的人不该列: %s", got)
	}
	all, _ := q.Who("")
	mustContain(t, all, "共 3 人", "李凯涛", "包磊", "张家丽")
}

func TestHowto(t *testing.T) {
	q := peopleFixture(t)
	got, err := q.Howto("正式库 SQL")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, got, "正式库执行 SQL [howto]", "1. 写纯 DML", "3. 转交有权限的同事", "包磊 (person:baolei)", "飞书 (tool:feishu)")
	acct, _ := q.Howto("aws")
	mustContain(t, acct, "AWS 个人账号 [account]", "读：自动", "写：先与人确认", "持有人", "李凯涛")
	repo, _ := q.Howto("vela-kit")
	mustContain(t, repo, "评审人（采集）")
	if i, j := strings.Index(repo, "张家丽"), strings.Index(repo, "包磊"); i < 0 || j < 0 || i > j {
		t.Errorf("评审人应按次数从多到少（家丽 12 > 包磊 3）:\n%s", repo)
	}
	dir, _ := q.Howto("")
	mustContain(t, dir, "[howto]", "[tool]", "[account]")
}

func TestNode_ShowsPeopleEdges(t *testing.T) {
	q := peopleFixture(t)
	got, err := q.Node("person:jiali")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, got, "REPORTS_TO person:baolei", "MENTIONS")
}

func TestWho_RecentChatItemsNotCrowdedOut(t *testing.T) {
	q := peopleFixture(t)
	st := &store.Store{DB: q.DB}
	var nodes []store.Node
	var edges []store.Edge
	for i := 0; i < 15; i++ { // 会话决策多于 kg_who 的 12 条上限
		id := fmt.Sprintf("decision:s2:%02d", i)
		nodes = append(nodes, store.Node{ID: id, Kind: "decision", Name: "x", File: "/s2.jsonl", Line: i + 1, Text: fmt.Sprintf("决策 %d 交家丽", i)})
		edges = append(edges, store.Edge{Src: id, Dst: "person:jiali", Kind: "MENTIONS"})
	}
	if err := st.Replace("sess:s2", nodes, edges); err != nil {
		t.Fatal(err)
	}
	chat := []store.Node{{ID: "chat:2026-12-17:abcd1234:0", Kind: "chatitem", Name: "单聊", File: "https://applink/x", Text: "【等我回复】家丽等我确认卡片字段"}}
	if err := st.Replace("chats-2026-12-17", chat, []store.Edge{{Src: chat[0].ID, Dst: "person:jiali", Kind: "MENTIONS"}}); err != nil {
		t.Fatal(err)
	}
	got, err := q.Who("家丽")
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, got, "共 17，列 12", "[chatitem] 【等我回复】家丽等我确认卡片字段")
}
