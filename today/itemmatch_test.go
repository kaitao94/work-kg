package today

import (
	"fmt"
	"strings"
	"testing"
)

func TestMatchPayloadAndParse(t *testing.T) {
	long := strings.Repeat("第一批小改上测试服，", 13) + "卡包样例字段未核（等用户存附件）"
	n := []*Trace{{Source: SrcLedger, Title: Trunc(long, 120), Text: long}}
	in := MatchInput{Today: "2026-12-18",
		Items: []MatchItem{{ID: "it-0001", Title: traceDesc(n, ""), Who: []string{"赵雨蕾"}, PRs: []string{"o/a#24"}}},
		Cands: []MatchCand{{Key: "c2", Title: "赵雨蕾等我确认卡包样例字段"}}}
	p := MatchPayload(in)
	if !strings.Contains(p, "卡包样例字段未核") || !strings.Contains(p, "it-0001") || !strings.Contains(p, "（PR：o/a#24）") || !strings.Contains(p, "c2 赵雨蕾等我确认") {
		t.Errorf("给模型的台账行要是整行（后半句的待定点不能被截掉）：\n%s", p)
	}
	got, err := ParseMatchOutput([]byte(`{"pairs":[{"cand":"c2","item":"it-0001"}]}`))
	if err != nil || fmt.Sprint(got) != "[{c2 it-0001}]" {
		t.Errorf("解析：%v %v", got, err)
	}
	if _, err := ParseMatchOutput([]byte(`坏`)); err == nil {
		t.Error("坏输出要报错（调用方退回文本相似）")
	}
}
