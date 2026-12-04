package docs

import (
	"sort"
	"testing"
	"unicode/utf8"
)

func testDict() *Dict {
	return &Dict{
		tables:  map[string]string{"ai_chat_user": "table:ai_chat_user"},
		methods: map[string][]string{"ReminderHandler.Create": {"go:a.ReminderHandler.Create"}},
		routes: map[string][]string{
			// LoadDict 收完整路径和它所有 ≥2 段的后缀
			"/api/v1/reminders/create": {"route:cj:/api/v1/reminders/create"},
			"/reminders/create":        {"route:cj:/api/v1/reminders/create"},
			"/x/list":                  {"r1", "r2", "r3", "r4"}, // 超过 fanout，太含糊
		},
	}
}

func TestMentions(t *testing.T) {
	got := testDict().Mentions("改 AI_CHAT_USER 表，见 ReminderHandler.Create，调 POST /api/v1/reminders/create；另 /x/list 与 users")
	sort.Strings(got)
	want := []string{"go:a.ReminderHandler.Create", "route:cj:/api/v1/reminders/create", "table:ai_chat_user"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestTruncateUTF8KeepsWholeRunes(t *testing.T) {
	s := "ab中文"
	for n := 0; n <= len(s); n++ {
		got := truncateUTF8(s, n)
		if !utf8.ValidString(got) || len(got) > n {
			t.Fatalf("n=%d got %q", n, got)
		}
	}
	if got := truncateUTF8(s, 4); got != "ab" {
		t.Fatalf("got %q", got)
	}
}

func TestExcludedMatchesWholePathSegment(t *testing.T) {
	ex := []string{"web", "a/b"}
	cases := map[[2]string]bool{
		{"web", "web"}:             true,
		{"web-react", "web-react"}: false,
		{"c", "a/b/c"}:             true,
		{"bc", "a/bc"}:             false,
		{".git", ".git"}:           true,
	}
	for in, want := range cases {
		if got := excluded(in[0], in[1], ex); got != want {
			t.Errorf("excluded(%q,%q) = %v, want %v", in[0], in[1], got, want)
		}
	}
}
