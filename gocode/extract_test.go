package gocode

import (
	"path/filepath"
	"testing"

	"github.com/kaitao94/work-kg/store"
)

const pkgH = "go:example.com/svc/handler."

func extractFixture(t *testing.T) *Result {
	t.Helper()
	dir, _ := filepath.Abs("testdata/svc")
	res, err := Extract(Options{
		Repo: "svc", Dir: dir, KnownPrefix: []string{"example.com/svc"},
		ClientPkgs: []string{"client"}, DIGroups: map[string]string{"api": "/aichat/api"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range res.Warnings {
		t.Logf("warning: %s", w)
	}
	return res
}

func hasNode(res *Result, id string) bool {
	for _, n := range res.Nodes {
		if n.ID == id {
			return true
		}
	}
	return false
}

func hasEdge(res *Result, src, dst, kind string) bool {
	for _, e := range res.Edges {
		if e.Src == src && e.Dst == dst && e.Kind == kind {
			return true
		}
	}
	return false
}

func edgesTo(res *Result, dst, kind string) []store.Edge {
	var out []store.Edge
	for _, e := range res.Edges {
		if e.Dst == dst && e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// 同包不同接收者的同名方法必须是两个节点（codebase-memory-mcp #3181 的缺陷）。
func TestSameNameMethodsKeepReceiver(t *testing.T) {
	res := extractFixture(t)
	for _, id := range []string{pkgH + "ReminderHandler.Create", pkgH + "CampaignHandler.Create"} {
		if !hasNode(res, id) {
			t.Errorf("missing node %s", id)
		}
	}
}

// ServeMux 路由：去掉方法前缀，剥掉 wrap(...) 包装层，连到真正的 handler 方法。
func TestServeMuxRouteUnwrapsHandler(t *testing.T) {
	res := extractFixture(t)
	rid := "route:svc:/api/v1/reminders/create"
	if !hasEdge(res, rid, pkgH+"ReminderHandler.Create", "HANDLES") {
		t.Fatalf("route %s not linked to ReminderHandler.Create; edges=%v", rid, edgesFrom(res, rid))
	}
	if hasEdge(res, rid, pkgH+"CampaignHandler.Create", "HANDLES") {
		t.Fatal("route linked to CampaignHandler.Create")
	}
}

func edgesFrom(res *Result, src string) []store.Edge {
	var out []store.Edge
	for _, e := range res.Edges {
		if e.Src == src {
			out = append(out, e)
		}
	}
	return out
}

// RegInfo 只写相对路径；前缀按「构造函数返回接口 → 函数体 return 的具体类型 → dig 分组」还原。
func TestRegInfoGetsDIGroupPrefix(t *testing.T) {
	res := extractFixture(t)
	if !hasEdge(res, "route:svc:/aichat/api/earlyaccess/status", pkgH+"chatCtrl.status", "HANDLES") {
		t.Fatalf("RegInfo route missing dig prefix; routes=%v", res.Routes)
	}
}

func TestTables(t *testing.T) {
	res := extractFixture(t)
	cases := []struct {
		name, src, table string
		want             bool
	}{
		{"拼接的包级 SQL 常量", pkgH + "ReminderHandler.List", "table:push_reminders", true},
		{"引用带 TableName 的模型结构体", pkgH + "ReminderHandler.Save", "table:push_reminders", true},
		{"INSERT INTO 表", pkgH + "Upsert", "table:push_stats", true},
		{"ON DUPLICATE KEY UPDATE 后的列名不是表", pkgH + "Upsert", "table:status", false},
	}
	for _, c := range cases {
		if got := hasEdge(res, c.src, c.table, "USES_TABLE"); got != c.want {
			t.Errorf("%s: %s -> %s = %v, want %v", c.name, c.src, c.table, got, c.want)
		}
	}
}

func TestImplementsAndClientCalls(t *testing.T) {
	res := extractFixture(t)
	if !hasEdge(res, pkgH+"ReminderHandler.Create", pkgH+"Store.Create", "IMPLEMENTS") {
		t.Error("ReminderHandler.Create should implement Store.Create")
	}
	if len(edgesTo(res, pkgH+"Store.Create", "IMPLEMENTS")) != 2 {
		t.Error("both handlers should implement Store.Create")
	}
	refs := res.ClientCalls["go:example.com/svc/client.CreateReminder"]
	if len(refs) != 1 || refs[0].Path != "/reminders/create" {
		t.Errorf("client path literal not captured: %v", refs)
	}
}
