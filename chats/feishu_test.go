package chats

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// fakeGW 按参数返回预置的 feishu-gw / gh 输出，并记下每次调用。
type fakeGW struct {
	pages map[string]string // page_token（空 = 首页）→ JSON
	calls [][]string
}

func (f *fakeGW) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	tok := ""
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "--page_token="); ok {
			tok = v
		}
	}
	out, ok := f.pages[tok]
	if !ok {
		return nil, fmt.Errorf("unexpected token %q", tok)
	}
	return []byte(out), nil
}

func TestFeishuConversationsPaging(t *testing.T) {
	gw := &fakeGW{pages: map[string]string{
		"":   `{"chats":[{"chat_id":"oc_1","name":"A","chat_mode":"group"}],"has_more":true,"page_token":"t2"}`,
		"t2": `{"chats":[{"chat_id":"oc_2","name":"B","chat_mode":"p2p","p2p_target_type":"bot"}],"has_more":false,"page_token":""}`,
	}}
	got, err := FeishuGW{Run: gw.run}.Conversations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].P2PTargetType != "bot" || len(gw.calls) != 2 {
		t.Errorf("应翻两页：%+v calls=%d", got, len(gw.calls))
	}
}

func gwMsg(tm, sender, typ, content string, deleted any) map[string]any {
	return map[string]any{"create_time": tm, "sender": map[string]any{"name": sender, "sender_type": "user"},
		"msg_type": typ, "content": content, "message_app_link": "https://applink/" + tm, "deleted": deleted}
}

func page(msgs []map[string]any, more bool, next string) string {
	b, _ := json.Marshal(map[string]any{"messages": msgs, "has_more": more, "page_token": next})
	return string(b)
}

func TestFeishuMessagesWindowCapAndOrder(t *testing.T) {
	// 倒序返回：第一页 10:03 10:02，第二页 10:01 + 一条前一天的（窗口外）+ 一条已撤回
	gw := &fakeGW{pages: map[string]string{
		"": page([]map[string]any{
			gwMsg("2026-12-17 10:03", "方瑶", "text", "c", "False"),
			gwMsg("2026-12-17 10:02", "方瑶", "file", `<file key="k" name="a.md"/>`, false),
		}, true, "p2"),
		"p2": page([]map[string]any{
			gwMsg("2026-12-17 10:01", "包磊", "text", "a", "False"),
			gwMsg("2026-12-17 10:00", "包磊", "text", "撤回的", "True"),
			gwMsg("2026-12-16 23:59", "包磊", "text", "前一天", "False"),
		}, false, ""),
	}}
	start, end, _ := DayWindow("2026-12-17", sh)
	g := FeishuGW{Run: gw.run, Loc: sh}
	msgs, dropped, err := g.Messages(context.Background(), "oc_1", start, end, 400)
	if err != nil {
		t.Fatal(err)
	}
	if dropped != 0 || len(msgs) != 3 || msgs[0].Content != "a" || msgs[1].Content != "[文件] a.md" || msgs[2].Content != "c" {
		t.Fatalf("应升序、去撤回、去窗口外：dropped=%d %+v", dropped, msgs)
	}
	args := strings.Join(gw.calls[0], " ")
	for _, w := range []string{"biz.im.messages.list", "--chat_id=oc_1", "--start=2026-12-17T00:00:00+08:00", "--end=2026-12-18T00:00:00+08:00", "--sort=desc"} {
		if !strings.Contains(args, w) {
			t.Errorf("调用参数缺 %s：%s", w, args)
		}
	}

	// 上限 1：第一页就攒够 2 条 > 1，停止翻页，只留最近 1 条
	gw.calls = nil
	msgs, dropped, err = g.Messages(context.Background(), "oc_1", start, end, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(gw.calls) != 1 || len(msgs) != 1 || msgs[0].Content != "c" || dropped < 1 {
		t.Errorf("超上限应只取最近 1 条且不再翻页：calls=%d msgs=%+v dropped=%d", len(gw.calls), msgs, dropped)
	}
	if msgs[0].Time.Format(time.RFC3339) != "2026-12-17T10:03:00+08:00" {
		t.Errorf("时间应按上海解析：%s", msgs[0].Time)
	}
}

func TestGhPR(t *testing.T) {
	var got []string
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		got = append([]string{name}, args...)
		return []byte(`{"state":"MERGED","title":"修复推送"}`), nil
	}
	state, title, err := GhPR{Run: run}.PR(context.Background(), "MyVitals/ai-employee", 7)
	if err != nil || state != "MERGED" || title != "修复推送" {
		t.Fatalf("%s %s %v", state, title, err)
	}
	if strings.Join(got, " ") != "gh pr view 7 -R MyVitals/ai-employee --json state,title" {
		t.Errorf("命令：%v", got)
	}
}
