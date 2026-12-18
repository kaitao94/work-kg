package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseKeepsOnlyReadableTextWithLineNumbers(t *testing.T) {
	lines := []string{
		`{"type":"summary","summary":"x"}`,
		`{"type":"user","sessionId":"s1","cwd":"/w","timestamp":"t1","message":{"role":"user","content":"先查图 <system-reminder>秘密提醒</system-reminder>"}}`,
		`{"type":"assistant","sessionId":"s1","message":{"role":"assistant","content":[{"type":"thinking","thinking":"内心"},{"type":"text","text":"结论：A"},{"type":"tool_use","name":"Bash","input":{}}]}}`,
		`{"type":"user","sessionId":"s1","message":{"role":"user","content":[{"type":"tool_result","content":"工具输出"}]}}`,
		`{"type":"user","isMeta":true,"sessionId":"s1","message":{"role":"user","content":"元信息"}}`,
		`not json`,
		`{"type":"user","sessionId":"s1","message":{"role":"user","content":"按 C 做"}}`,
	}
	// 文件名是 s1，首行 sessionId 是父会话 parent：ID 必须取文件名
	lines[1] = strings.Replace(lines[1], `"sessionId":"s1"`, `"sessionId":"parent"`, 1)
	// 最后一行没有换行 = 还在写的半行，不解析（Claude Code 每行都以换行结尾，下次补齐后再收）
	half := `{"type":"user","sessionId":"s1","message":{"role":"user","content":"半行"}}`
	s, err := Parse(writeFile(t, "s1.jsonl", strings.Join(lines, "\n")+"\n"+half))
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != "s1" || s.Cwd != "/w" || s.Start != "t1" {
		t.Fatalf("meta = %+v", s)
	}
	want := []Msg{{2, "user", "先查图"}, {3, "assistant", "结论：A"}, {7, "user", "按 C 做"}}
	if len(s.Msgs) != len(want) {
		t.Fatalf("msgs = %+v", s.Msgs)
	}
	for i, m := range want {
		if s.Msgs[i] != m {
			t.Errorf("msg %d = %+v, want %+v", i, s.Msgs[i], m)
		}
	}
}

func TestChunksSplitAtMessageBoundaryAndKeepLineTags(t *testing.T) {
	s := &Session{Msgs: []Msg{{1, "user", strings.Repeat("a", 40)}, {5, "assistant", strings.Repeat("b", 40)}, {9, "user", "c"}}}
	got := s.Chunks(70)
	if len(got) != 2 {
		t.Fatalf("chunks = %d: %q", len(got), got)
	}
	if !strings.HasPrefix(got[0], "[L1 用户]") || !strings.HasPrefix(got[1], "[L5 助手]") || !strings.Contains(got[1], "[L9 用户] c") {
		t.Fatalf("chunks = %q", got)
	}
	// 单条超长消息自成一段，不丢
	if n := len((&Session{Msgs: []Msg{{1, "user", strings.Repeat("x", 200)}}}).Chunks(70)); n != 1 {
		t.Fatalf("oversize msg chunks = %d", n)
	}
}

func TestLoadEnvParsesExportAndQuotesAndRequiresKeys(t *testing.T) {
	p := writeFile(t, "e.env", "# c\nexport ANTHROPIC_BASE_URL=\"https://gw\"\nANTHROPIC_AUTH_TOKEN='tok'\nOTHER=x\n")
	env, err := LoadEnv(p, "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	if env["ANTHROPIC_BASE_URL"] != "https://gw" || env["ANTHROPIC_AUTH_TOKEN"] != "tok" || len(env) != 2 {
		t.Fatalf("env = %v", env)
	}
	if _, err := LoadEnv(p, "MISSING"); err == nil {
		t.Fatal("missing key should error")
	}
}

func TestBuildLinksItemsToSessionWithEvidence(t *testing.T) {
	s := &Session{ID: "s1", Path: "/p.jsonl", Msgs: []Msg{{1, "user", "题目"}}}
	nodes, edges := Build(s, []Item{{Kind: "decision", Topic: "图谱", Text: "用 ai_chat_user 表", Line: 1}},
		func(text string) []string { return []string{"table:ai_chat_user"} })
	if len(nodes) != 2 || nodes[1].ID != "decision:s1:0" || nodes[1].Line != 1 || nodes[1].Repo != "sess:s1" {
		t.Fatalf("nodes = %+v", nodes)
	}
	if len(edges) != 2 || edges[0].Kind != "DECIDED_IN" || edges[0].Evidence != "/p.jsonl:1" || edges[1].Dst != "table:ai_chat_user" {
		t.Fatalf("edges = %+v", edges)
	}
}

func TestBuildSnapsUnknownLineToNearestMessage(t *testing.T) {
	s := &Session{ID: "s1", Path: "/p.jsonl", Msgs: []Msg{{3, "user", "a"}, {10, "assistant", "b"}, {20, "user", "c"}}}
	for in, want := range map[int]int{0: 3, 3: 3, 12: 10, 16: 20, 999: 20} {
		nodes, _ := Build(s, []Item{{Kind: "todo", Topic: "t", Text: "x", Line: in}}, nil)
		if got := nodes[1].Line; got != want {
			t.Errorf("line %d -> %d, want %d", in, got, want)
		}
	}
}
