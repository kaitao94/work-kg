package mcp

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaitao94/work-kg/query"
	"github.com/kaitao94/work-kg/store"
)

// 一张小图：route → Handler.Create → (经接口 IRepo.Save) ← Repo.Save → 表；cronjob client 跨服务调这个 route；
// 另有同名 Other.Create，验证不会被混进调用方。
func fixture(t *testing.T) query.Q {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "kg.db"))
	if err != nil {
		t.Fatal(err)
	}
	const (
		route   = "route:svc:/api/v1/reminders/create"
		handler = "go:svc/handler.ReminderHandler.Create"
		other   = "go:svc/other.Other.Create"
		repoM   = "go:svc/repo.Repo.Save"
		iface   = "go:svc/repo.IRepo.Save"
		client  = "go:chat/client.Client.CreateReminder"
		table   = "table:cron_tasks"
	)
	nodes := []store.Node{
		{ID: route, Kind: "route", Name: "/api/v1/reminders/create", Repo: "svc"},
		{ID: handler, Kind: "method", Name: "Create", Repo: "svc", File: "handler/h.go", Line: 10},
		{ID: other, Kind: "method", Name: "Create", Repo: "svc"},
		{ID: "go:svc/vela.reminderHandler.create", Kind: "method", Name: "create", Repo: "svc"}, // 只差大小写
		{ID: repoM, Kind: "method", Name: "Save", Repo: "svc"},
		{ID: table, Kind: "table", Name: "cron_tasks", Repo: "svc"},
	}
	edges := []store.Edge{
		{Src: route, Dst: handler, Kind: "HANDLES", Evidence: "r.go:1"},
		{Src: handler, Dst: iface, Kind: "CALLS", Evidence: "h.go:12"},
		{Src: repoM, Dst: iface, Kind: "IMPLEMENTS", Evidence: "repo.go:3"},
		{Src: repoM, Dst: table, Kind: "USES_TABLE", Evidence: "repo.go:5"},
	}
	if err := st.Write("svc", nodes, edges); err != nil {
		t.Fatal(err)
	}
	if err := st.Write("chat", []store.Node{{ID: client, Kind: "method", Name: "CreateReminder", Repo: "chat"}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.Write("links", nil, []store.Edge{{Src: client, Dst: route, Kind: "CROSS_HTTP", Evidence: "c.go:9"}}); err != nil {
		t.Fatal(err)
	}
	sess := []store.Node{{ID: "decision:s1:0", Kind: "decision", Name: "提醒", Repo: "sess:s1", File: "/s.jsonl", Line: 42, Text: "提醒：cron_tasks 只增不删"}}
	if err := st.Write("sess:s1", sess, []store.Edge{{Src: "decision:s1:0", Dst: table, Kind: "MENTIONS", Evidence: "/s.jsonl:42"}}); err != nil {
		t.Fatal(err)
	}
	return query.Q{DB: st.DB}
}

func rpc(t *testing.T, q query.Q, lines ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	if err := Serve(q, strings.NewReader(strings.Join(lines, "\n")), &out); err != nil {
		t.Fatal(err)
	}
	var res []map[string]any
	dec := json.NewDecoder(&out)
	for dec.More() {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatal(err)
		}
		res = append(res, m)
	}
	return res
}

func callText(t *testing.T, q query.Q, tool string, args string) string {
	t.Helper()
	res := rpc(t, q, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`)
	if len(res) != 1 {
		t.Fatalf("responses = %v", res)
	}
	r := res[0]["result"].(map[string]any)
	text := r["content"].([]any)[0].(map[string]any)["text"].(string)
	if r["isError"] == true {
		t.Fatalf("%s error: %s", tool, text)
	}
	return text
}

func TestHandshakeAndToolList(t *testing.T) {
	q := fixture(t)
	res := rpc(t, q,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"nope"}`)
	if len(res) != 3 { // 通知不回
		t.Fatalf("got %d responses: %v", len(res), res)
	}
	if v := res[0]["result"].(map[string]any)["protocolVersion"]; v != "2025-06-18" {
		t.Fatalf("protocolVersion = %v", v)
	}
	if n := len(res[1]["result"].(map[string]any)["tools"].([]any)); n != len(tools) {
		t.Fatalf("tools = %d", n)
	}
	if res[2]["error"] == nil {
		t.Fatal("unknown method should error")
	}
}

func TestCallersGoThroughInterfaceAndKeepSameNameApart(t *testing.T) {
	q := fixture(t)
	// Repo.Save 没有直接调用方，只能经接口 IRepo.Save 找到 Handler.Create
	got := callText(t, q, "kg_callers", `{"name":"Repo.Save"}`)
	if !strings.Contains(got, "ReminderHandler.Create") {
		t.Fatalf("callers via interface missing:\n%s", got)
	}
	// 只差大小写的符号不算候选
	if got := callText(t, q, "kg_callers", `{"name":"ReminderHandler.Create"}`); strings.Contains(got, "候选") {
		t.Fatalf("case-insensitive match leaked a candidate:\n%s", got)
	}
	// 「Create」有两个同名方法，必须让调用方选，不能混在一起
	if got := callText(t, q, "kg_callers", `{"name":"Create"}`); !strings.Contains(got, "候选") {
		t.Fatalf("ambiguous name should list candidates:\n%s", got)
	}
}

func TestImpactReachesRouteAndCrossServiceCaller(t *testing.T) {
	got := callText(t, fixture(t), "kg_impact", `{"name":"Repo.Save","depth":4}`)
	for _, want := range []string{"对外路由 1 个", "route:svc:/api/v1/reminders/create", "go:chat/client.Client.CreateReminder"} {
		if !strings.Contains(got, want) {
			t.Fatalf("impact missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Other.Create") {
		t.Fatalf("same-name method leaked into impact:\n%s", got)
	}
}

func TestTableShowsUsersAndSessionDecisionWithSourceLine(t *testing.T) {
	got := callText(t, fixture(t), "kg_table", `{"name":"cron_tasks"}`)
	for _, want := range []string{"go:svc/repo.Repo.Save", "只增不删", "/s.jsonl:42"} {
		if !strings.Contains(got, want) {
			t.Fatalf("table missing %q:\n%s", want, got)
		}
	}
}

func TestRouteAndSearch(t *testing.T) {
	q := fixture(t)
	got := callText(t, q, "kg_route", `{"path":"reminders/create"}`)
	if !strings.Contains(got, "处理函数: go:svc/handler.ReminderHandler.Create") || !strings.Contains(got, "跨服务调用方: go:chat/client.Client.CreateReminder") {
		t.Fatalf("route:\n%s", got)
	}
	if got := callText(t, q, "kg_search", `{"query":"只增不删","repo":"sess:"}`); !strings.Contains(got, "decision:s1:0") {
		t.Fatalf("search:\n%s", got)
	}
	// 中文短词（<3 字符）trigram 索引查不到，要走 LIKE；与长词组合时取交集
	for _, qs := range []string{`{"query":"不删"}`, `{"query":"cron_tasks 不删"}`} {
		if got := callText(t, q, "kg_search", qs); !strings.Contains(got, "decision:s1:0") {
			t.Fatalf("short-term search %s:\n%s", qs, got)
		}
	}
	// 短词里的 _ 是字面量，不是 LIKE 单字符通配（否则 "o_" 会命中 other / Other 等）
	if got := callText(t, q, "kg_search", `{"query":"o_"}`); !strings.Contains(got, "没有命中") {
		t.Fatalf("LIKE wildcard not escaped:\n%s", got)
	}
	if got := callText(t, q, "kg_search", `{"query":"cron_tasks 不存在词"}`); strings.Contains(got, "decision:s1:0") {
		t.Fatalf("terms must AND:\n%s", got)
	}
}
