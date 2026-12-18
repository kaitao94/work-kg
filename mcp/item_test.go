package mcp

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaitao94/work-kg/people"
	"github.com/kaitao94/work-kg/query"
	"github.com/kaitao94/work-kg/store"
	"github.com/kaitao94/work-kg/today"
)

// itemFixture 用 today 的真实写图路径（GraphItems）写两件事项：图里已有一个聊天节点和一个人，另一条痕迹指向的节点不在图里。
func itemFixture(t *testing.T) query.Q {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "kg.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write("chats-2026-12-18", []store.Node{{ID: "chat:2026-12-18:h:0", Kind: "chatitem", Name: "卡包字段", Repo: "chats-2026-12-18"}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.Write("people", []store.Node{{ID: people.PPerson + "zhaoyulei", Kind: "person", Name: "赵雨蕾", Repo: "people"}}, nil); err != nil {
		t.Fatal(err)
	}
	items := []*today.Item{
		{ID: "it-0001", Title: "确认 B 版卡包样例字段", Who: []string{"赵雨蕾"}, Status: today.StWaitMe, Opened: "2026-12-17", LastSeen: "2026-12-18",
			History: []today.StatusChange{{Date: "2026-12-17", To: today.StNew, Reason: "首次出现"}, {Date: "2026-12-18", From: today.StNew, To: today.StWaitMe, Reason: "信号变化"}},
			Traces: []*today.Trace{
				{Source: today.SrcChat, Title: "赵雨蕾等我确认卡包样例字段", Where: "飞书单聊·赵雨蕾", NodeID: "chat:2026-12-18:h:0", First: "2026-12-18", Last: "2026-12-18", Who: []string{"赵雨蕾"},
					Links: []today.Link{{Text: "飞书", URL: "https://applink.feishu.cn/x"}}},
				{Source: today.SrcLedger, Title: "卡包样例字段未核", Where: "Vela接口协议", File: "/d/台账.md", Line: 259, First: "2026-12-17", Last: "2026-12-18"},
				{Source: today.SrcChat, Title: "旧的", NodeID: "chat:gone:0", First: "2026-12-17", Last: "2026-12-17"},
			}},
		{ID: "it-0002", Title: "合 cronjob#24", Status: today.StDone, Opened: "2026-12-17", ClosedOn: "2026-12-18", CloseReason: "PR 全部合并 / 关闭：cronjob#24 已合并",
			PRs: []string{"myvitals/ihealth-vela-backend-cronjob#24"}},
	}
	personOf := func(n string) string {
		if n == "赵雨蕾" {
			return "zhaoyulei"
		}
		return ""
	}
	if err := (today.GraphItems{Store: st}).WriteItems(context.Background(), items, "2026-12-18", personOf); err != nil {
		t.Fatal(err)
	}
	return query.Q{DB: st.DB}
}

func TestKgItem(t *testing.T) {
	q := itemFixture(t)
	byID := callText(t, q, "kg_item", `{"query":"it-0001"}`)
	for _, want := range []string{
		"it-0001 【等我】确认 B 版卡包样例字段", "已挂 1 天", "2026-12-18 新来的 → 等我：信号变化",
		"[聊天] 飞书单聊·赵雨蕾", "https://applink.feishu.cn/x", "人：赵雨蕾", "/d/台账.md:259",
		"TRACKS", "chat:2026-12-18:h:0", "MENTIONS", "person:zhaoyulei",
	} {
		if !strings.Contains(byID, want) {
			t.Errorf("按编号查缺 %q：\n%s", want, byID)
		}
	}
	if strings.Contains(byID, "chat:gone:0 ") || strings.Contains(byID, "→ chat:gone") {
		t.Errorf("图里不存在的节点不连边：\n%s", byID)
	}
	if got := callText(t, q, "kg_item", `{"query":"item:it-0002"}`); !strings.Contains(got, "【已完成】") || !strings.Contains(got, "关闭：2026-12-18 PR 全部合并") {
		t.Errorf("已完成事项带关闭日期与原因：\n%s", got)
	}
	if got := callText(t, q, "kg_item", `{"query":"卡包 赵雨蕾"}`); !strings.Contains(got, "it-0001") || strings.Contains(got, "it-0002") {
		t.Errorf("关键词取交集：\n%s", got)
	}
	if got := callText(t, q, "kg_item", `{"query":"it-0001 it-0002"}`); !strings.Contains(got, "没有事项匹配") {
		t.Errorf("编号写法不对按关键词找：\n%s", got)
	}
	for _, short := range []string{"it-1", "IT-01", "item:it-1", " it-00001 "} { // 编号短写 / 大写 / 多补零归一成 it-0001
		if got := callText(t, q, "kg_item", `{"query":"`+short+`"}`); !strings.Contains(got, "it-0001 【等我】") {
			t.Errorf("%q 要归一成 it-0001：\n%s", short, got)
		}
	}
	if got := callText(t, q, "kg_item", `{"query":"it-99"}`); !strings.Contains(got, "没有事项 it-0099") {
		t.Errorf("短写的不存在编号按归一后报：\n%s", got)
	}
	if got := callText(t, q, "kg_item", `{"query":"it-0099"}`); !strings.Contains(got, "没有事项 it-0099") {
		t.Errorf("编号不存在：\n%s", got)
	}
}
