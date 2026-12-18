package sessions

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func userLine(text string) string {
	return fmt.Sprintf(`{"type":"user","sessionId":"s1","cwd":"/w","timestamp":"t","message":{"role":"user","content":%q}}`, text)
}

func asstLine(text string) string {
	return fmt.Sprintf(`{"type":"assistant","sessionId":"s1","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`, text)
}

func toolLine() string {
	return `{"type":"assistant","sessionId":"s1","message":{"role":"assistant","content":[{"type":"tool_use","name":"Bash","input":{}}]}}`
}

func jsonl(lines ...string) []byte { return []byte(strings.Join(lines, "\n") + "\n") }

// fakeExtractor 记下收到的段，按段里「新增记录」部分（没有就整段）的每条消息返回一条 todo；
// 另外故意从前文里抽一条（行号落在前文），验证会被丢掉。
type fakeExtractor struct {
	chunks []string
	err    error
}

func (f *fakeExtractor) fn(_ context.Context, chunk string) ([]Item, error) {
	f.chunks = append(f.chunks, chunk)
	if f.err != nil {
		return nil, f.err
	}
	var items []Item
	body := chunk
	if i := strings.Index(chunk, tailNewHead); i >= 0 {
		ctx := chunk[:i]
		body = chunk[i:]
		var l int
		if j := strings.Index(ctx, "[L"); j >= 0 {
			fmt.Sscanf(ctx[j:], "[L%d", &l)
			items = append(items, Item{Kind: "todo", Topic: "前文", Text: "从前文抽的", Line: l})
		}
	}
	for _, part := range strings.Split(body, "[L")[1:] {
		var l int
		fmt.Sscanf(part, "%d", &l)
		items = append(items, Item{Kind: "todo", Topic: "t", Text: fmt.Sprintf("第 %d 行", l), Line: l})
	}
	return items, nil
}

func run(t *testing.T, data []byte, e CacheEntry, cached bool, ex ExtractFunc) (UpdateResult, *Session) {
	t.Helper()
	s, err := ParseBytes("/p/s1.jsonl", data)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Update(context.Background(), s, data, int64(len(data)), 1, e, cached, 80000, ex)
	if err != nil {
		t.Fatal(err)
	}
	return res, s
}

func TestUpdate_AppendOnlyExtractsTailAndKeepsOldItems(t *testing.T) {
	v1 := jsonl(userLine("先查图"), asstLine("结论：A"))
	f := &fakeExtractor{}
	r1, s1 := run(t, v1, CacheEntry{}, false, f.fn)
	if r1.Mode != ModeFull || len(r1.Entry.Items) != 2 || r1.Entry.Offset != int64(len(v1)) || r1.Entry.PrefixHash == "" {
		t.Fatalf("首次整段抽：%+v", r1)
	}
	oldNodes, _ := Build(s1, r1.Entry.Items, nil)

	v2 := append(append([]byte(nil), v1...), jsonl(toolLine(), userLine("按 C 做"), asstLine("好的，记下待办"))...)
	f.chunks = nil
	r2, s2 := run(t, v2, r1.Entry, true, f.fn)
	if r2.Mode != ModeTail || r2.Calls != 1 {
		t.Fatalf("只追加应走尾段、一次调用：%+v", r2)
	}
	chunk := f.chunks[0]
	newPart := chunk[strings.Index(chunk, tailNewHead):]
	if !strings.Contains(chunk, tailCtxHead) || !strings.Contains(chunk[:strings.Index(chunk, tailNewHead)], "结论：A") {
		t.Errorf("尾段应带前文上下文：%q", chunk)
	}
	if strings.Contains(newPart, "先查图") || !strings.Contains(newPart, "[L4 用户] 按 C 做") || !strings.Contains(newPart, "[L5 助手]") {
		t.Errorf("新增部分只含 L4/L5：%q", newPart)
	}
	items := r2.Entry.Items
	if len(items) != 4 || r2.New != 2 || items[2].Line != 4 || items[3].Line != 5 {
		t.Fatalf("旧 2 条 + 新 2 条（从前文抽的丢掉）：%+v", items)
	}
	for i := 0; i < 2; i++ {
		if items[i] != r1.Entry.Items[i] {
			t.Errorf("旧条目应原样保留：%+v vs %+v", items[i], r1.Entry.Items[i])
		}
	}
	newNodes, _ := Build(s2, items, nil)
	for i := range oldNodes[1:] { // 跳过会话节点
		if oldNodes[1+i].ID != newNodes[1+i].ID || oldNodes[1+i].Text != newNodes[1+i].Text {
			t.Errorf("旧条目节点 id / 内容不变：%v vs %v", oldNodes[1+i], newNodes[1+i])
		}
	}
	if newNodes[3].ID != "decision:s1:2" || newNodes[4].ID != "decision:s1:3" {
		t.Errorf("新节点序号接着排：%v %v", newNodes[3].ID, newNodes[4].ID)
	}
	if r2.Entry.Offset != int64(len(v2)) {
		t.Errorf("偏移推进到文件尾：%d", r2.Entry.Offset)
	}
}

func TestUpdate_RewriteOrTruncateExtractsFull(t *testing.T) {
	v1 := jsonl(userLine("先查图"), asstLine("结论：A"), userLine("第三条"))
	f := &fakeExtractor{}
	r1, _ := run(t, v1, CacheEntry{}, false, f.fn)

	rewritten := jsonl(userLine("先查表"), asstLine("结论：A"), userLine("第三条"), userLine("第四条")) // 前缀改了、整体变长
	f.chunks = nil
	r2, _ := run(t, rewritten, r1.Entry, true, f.fn)
	if r2.Mode != ModeFull || len(r2.Entry.Items) != 4 || strings.Contains(f.chunks[0], tailNewHead) {
		t.Errorf("前缀哈希对不上应整段重抽、条目整体替换：%+v", r2)
	}

	truncated := jsonl(userLine("先查图"))
	r3, _ := run(t, truncated, r1.Entry, true, f.fn)
	if r3.Mode != ModeFull || len(r3.Entry.Items) != 1 {
		t.Errorf("文件变短应整段重抽：%+v", r3)
	}
}

func TestUpdate_EmptyTailDoesNotCallModel(t *testing.T) {
	v1 := jsonl(userLine("先查图"), asstLine("结论：A"))
	f := &fakeExtractor{}
	r1, _ := run(t, v1, CacheEntry{}, false, f.fn)
	f.chunks = nil

	// 只多了工具调用（没有可读正文）
	v2 := append(append([]byte(nil), v1...), jsonl(toolLine(), toolLine())...)
	r2, _ := run(t, v2, r1.Entry, true, f.fn)
	if r2.Mode != ModeTail || r2.Calls != 0 || len(f.chunks) != 0 || len(r2.Entry.Items) != 2 || r2.Entry.Offset != int64(len(v2)) {
		t.Errorf("尾段没有可读消息：不调模型、条目不变、偏移推进：%+v", r2)
	}
	// 没有新的完整行（只多了半行）
	v3 := append(append([]byte(nil), v2...), []byte(userLine("半行"))...)
	r3, _ := run(t, v3, r2.Entry, true, f.fn)
	if r3.Mode != ModeSkip || r3.Calls != 0 || len(f.chunks) != 0 || r3.Entry.Offset != int64(len(v2)) {
		t.Errorf("只多半行：跳过、偏移停在最后一个完整行：%+v", r3)
	}
}

func TestPlanUpdate_LegacyEntryAndDry(t *testing.T) {
	v1 := jsonl(userLine("先查图"), asstLine("结论：A"))
	v2 := append(append([]byte(nil), v1...), jsonl(userLine("新的"))...)
	legacy := CacheEntry{Size: int64(len(v1)), Mtime: 1, Items: []Item{{Kind: "todo", Line: 1}}}
	if p := PlanUpdate(legacy, true, v2); p.Mode != ModeTail || p.From != 2 {
		t.Errorf("旧版缓存（只有 size）：按 size 当偏移走尾段：%+v", p)
	}
	if p := PlanUpdate(CacheEntry{Size: int64(len(v1)) - 3}, true, v2); p.Mode != ModeFull {
		t.Errorf("旧版 size 不在行尾：整段：%+v", p)
	}
	s, _ := ParseBytes("/p/s1.jsonl", v2)
	res, err := Update(context.Background(), s, v2, int64(len(v2)), 2, legacy, true, 80000, nil)
	if err != nil || res.Calls != 0 || res.Chunks != 1 || res.Chars == 0 || len(res.Entry.Items) != 1 {
		t.Errorf("-dry（ex=nil）只算字数、不动缓存：%+v %v", res, err)
	}
	if strings.Contains(fmt.Sprint(res.Entry), "prefix") {
		t.Error("dry 不应写偏移")
	}
}

func TestUpdate_ErrorReturnsErr(t *testing.T) {
	v1 := jsonl(userLine("先查图"))
	s, _ := ParseBytes("/p/s1.jsonl", v1)
	f := &fakeExtractor{err: errors.New("529")}
	if _, err := Update(context.Background(), s, v1, int64(len(v1)), 1, CacheEntry{}, false, 80000, f.fn); err == nil {
		t.Error("抽取失败要返回错误，调用方不写缓存")
	}
}

// 不听话的假模型：前文、新增一视同仁，段里每个 [Ln] 都抽一条，另加一条不带行号的。
func greedyExtract(chunks *[]string) ExtractFunc {
	return func(_ context.Context, chunk string) ([]Item, error) {
		*chunks = append(*chunks, chunk)
		var items []Item
		for _, part := range strings.Split(chunk, "[L")[1:] {
			var l int
			fmt.Sscanf(part, "%d", &l)
			items = append(items, Item{Kind: "todo", Topic: "t", Text: fmt.Sprintf("第 %d 行", l), Line: l})
		}
		return append(items, Item{Kind: "todo", Topic: "t", Text: "无行号"}), nil
	}
}

// 尾段切成多段时，第 k 段的前文里有第 k-1 段的新消息；过滤下限若用整体 from，这些会被抽两遍。
func TestUpdate_MultiChunkTailNoDuplicates(t *testing.T) {
	v1 := jsonl(userLine("先查图"), asstLine("结论：A"))
	var chunks []string
	ex := greedyExtract(&chunks)
	s1, _ := ParseBytes("/p/s1.jsonl", v1)
	r1, err := Update(context.Background(), s1, v1, int64(len(v1)), 1, CacheEntry{}, false, 80000, ex)
	if err != nil {
		t.Fatal(err)
	}
	v2 := append(append([]byte(nil), v1...), jsonl(
		userLine("第三行：把 A 方案落到测试服"), asstLine("第四行：好的，先跑门禁"), userLine("第五行：门禁过了再合"))...)
	s2, _ := ParseBytes("/p/s1.jsonl", v2)
	chunks = nil
	r2, err := Update(context.Background(), s2, v2, int64(len(v2)), 2, r1.Entry, true, 60, ex)
	if err != nil {
		t.Fatal(err)
	}
	if r2.Mode != ModeTail || r2.Chunks != 3 || !strings.Contains(chunks[2], "[L4") {
		t.Fatalf("应切成 3 段、后段前文含上一段的新消息：%+v\n%q", r2, chunks)
	}
	var lines, noLine []int
	for _, it := range r2.Entry.Items[len(r1.Entry.Items):] {
		if it.Text == "无行号" {
			noLine = append(noLine, it.Line)
		} else {
			lines = append(lines, it.Line)
		}
	}
	if fmt.Sprint(lines) != "[3 4 5]" {
		t.Errorf("每行只抽一遍（前文里的不管是旧的还是上一段的都丢）：%v", lines)
	}
	if fmt.Sprint(noLine) != "[3 4 5]" {
		t.Errorf("无行号的条目落到本段第一条新消息的行号：%v", noLine)
	}
}
