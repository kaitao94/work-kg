package today

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// 不变式：事项关闭 ⇔ 它的每条痕迹都已了结。PR 合并 / 关闭只了结 PR 看板痕迹和只等这些 PR 的台账行。

const (
	prA = "o/a#24"
	prB = "o/b#60"
)

func TestTraceDone_BySource(t *testing.T) {
	merged := map[string]string{prA: PRMerged, prB: PRClosed}
	open := map[string]string{prA: PRMerged, prB: PROpen}
	ledgerOpen := func(string) (string, bool, error) {
		return "# 台账\n- 2026-12-17 等用户合 a#24、b#60\n", false, nil
	}
	ledgerGone := func(string) (string, bool, error) { return "", true, nil }
	ledgerErr := func(string) (string, bool, error) { return "", false, errors.New("权限不够") }
	lt := &Trace{Source: SrcLedger, File: "/t.md", Line: 2, Text: "2026-12-17 等用户合 a#24、b#60", PRs: []string{prA, prB}}
	cases := []struct {
		name   string
		tr     *Trace
		states map[string]string
		ledger LedgerLookup
		want   string // 原因片段；"" = 还开着
	}{
		{"PR 看板：已合并", &Trace{Source: SrcPR, PR: prA}, merged, nil, "a#24 已合并"},
		{"PR 看板：已关闭", &Trace{Source: SrcPR, PR: prB}, merged, nil, "b#60 已关闭"},
		{"PR 看板：还开着", &Trace{Source: SrcPR, PR: prB}, open, nil, ""},
		{"PR 看板：状态未知", &Trace{Source: SrcPR, PR: prA}, nil, nil, ""},
		{"台账：所等 PR 全合", lt, merged, ledgerOpen, "台账行所等的PR 全部合并"},
		{"台账：所等 PR 还有开着的", lt, open, ledgerOpen, ""},
		{"台账：文件消失", lt, nil, ledgerGone, "台账文件已不存在"},
		{"台账：读不了不判，PR 全合仍了结", lt, merged, ledgerErr, "台账行所等的"},
		{"台账：读不了且无 PR 信号", lt, nil, ledgerErr, ""},
		{"台账：没 PR 的行不按 PR 了结", &Trace{Source: SrcLedger, File: "/t.md", Line: 2, Text: "2026-12-17 等用户合 a#24、b#60"}, merged, ledgerOpen, ""},
		{"聊天：有后续", &Trace{Source: SrcChat, Kind: KindWaiting, FollowUp: "已回复"}, nil, nil, "聊天后续已处理"},
		{"聊天：提到的 PR 合了也不算", &Trace{Source: SrcChat, Kind: KindWaiting, PRs: []string{prA}}, merged, nil, ""},
		{"会话：没有了结信号", &Trace{Source: SrcSession, File: "/s.jsonl", Line: 3}, merged, nil, ""},
		{"记忆：没有了结信号", &Trace{Source: SrcMemory, File: "m.md"}, merged, nil, ""},
	}
	for _, c := range cases {
		got := TraceDone(c.tr, c.states, TraceLookups{Ledger: c.ledger}, testResolver())
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s：%q，want %q", c.name, got, c.want)
		}
	}
}

// 走 Track 的关闭判定调用点：已有事项（昨天建的）+ 各种痕迹组合，看今天关不关、状态是什么。
func TestTrack_ClosesOnlyWhenAllTracesDone(t *testing.T) {
	const ledgerFile = "/x/Vela接口协议/台账.md"
	l259 := "2026-12-18 第一批上测试服：PR a#24、b#60 均合 develop。卡包样例字段未核（等用户存附件）"
	ledgerContent := "# 台账\n- " + l259 + "\n"
	ledgerTrace := func() *Trace {
		return &Trace{Source: SrcLedger, Kind: KindLedger, Decision: true, File: ledgerFile, Line: 2, Text: l259, PRs: []string{prA, prB}}
	}
	chatWait := func(follow string) *Trace {
		return &Trace{Source: SrcChat, Kind: KindWaiting, Waiting: true, Title: "赵雨蕾等我确认卡包样例字段", ConvHash: "h1", FollowUp: follow}
	}
	cases := []struct {
		name       string
		traces     []*Trace
		states     map[string]PRState
		wantStatus string
		wantWhy    string
	}{
		{"只有 PR 台账痕迹，PR 全合 → 关", []*Trace{ledgerTrace()},
			map[string]PRState{prA: {State: PRMerged}, prB: {State: PRMerged}}, StDone, "台账行所等的PR 全部合并"},
		{"PR 全合 + 等我的聊天没后续 → 不关，等我", []*Trace{ledgerTrace(), chatWait("")},
			map[string]PRState{prA: {State: PRMerged}, prB: {State: PRMerged}}, StWaitMe, ""},
		{"PR 全合 + 聊天有后续 → 关", []*Trace{ledgerTrace(), chatWait("已确认字段够用")},
			map[string]PRState{prA: {State: PRMerged}, prB: {State: PRMerged}}, StDone, "聊天后续已处理"},
		{"PR 一个没合 → 不关，台账仍等我", []*Trace{ledgerTrace()},
			map[string]PRState{prA: {State: PRMerged}, prB: {State: PROpen}}, StWaitMe, ""},
		{"PR 看板痕迹合了 → 关", []*Trace{{Source: SrcPR, Kind: KindPRMerge, PR: prA}},
			map[string]PRState{prA: {State: PRMerged}}, StDone, "a#24 已合并"},
		{"PR 看板还开着且我不用动 → 等别人", []*Trace{{Source: SrcPR, Kind: "pr-wait", PR: prA}},
			map[string]PRState{prA: {State: PROpen}}, StWaitElse, ""},
		{"PR 查失败 → 不关", []*Trace{ledgerTrace()},
			map[string]PRState{prA: {Err: "502"}, prB: {State: PRMerged}}, StWaitMe, ""},
		{"PR 全合 + 会话待办 → 永远关不掉（会话无了结信号）", []*Trace{ledgerTrace(), {Source: SrcSession, Kind: KindSession, File: "/s.jsonl", Line: 3}},
			map[string]PRState{prA: {State: PRMerged}, prB: {State: PRMerged}}, StDoing, ""},
	}
	for _, c := range cases {
		dir := t.TempDir()
		p := filepath.Join(dir, "items.json")
		it := &Item{ID: "it-0001", Title: "第一批上测试服", Status: StNew, Opened: "2026-12-17",
			History: []StatusChange{{Date: "2026-12-17", To: StNew, Reason: "首次出现"}}, Traces: c.traces}
		for _, tr := range c.traces {
			it.PRs = dedupe(append(it.PRs, waitPRs(tr)...))
		}
		if err := SaveBook(p, &Book{Version: 1, Next: 2, Items: []*Item{it}}); err != nil {
			t.Fatal(err)
		}
		tk := &ItemTracker{Path: p, PRState: &fakePRState{states: c.states},
			ReadFile: func(f string) ([]byte, error) {
				if f == ledgerFile {
					return []byte(ledgerContent), nil
				}
				return nil, fs.ErrNotExist
			}}
		out, err := tk.Track(context.Background(), "2026-12-18", nil, testResolver(), nil, TrackEnv{})
		if err != nil {
			t.Fatal(err)
		}
		got := out.Book.Items[0]
		if got.Status != c.wantStatus || !strings.Contains(got.CloseReason, c.wantWhy) || (c.wantStatus == StDone) != (got.ClosedOn == "2026-12-18") {
			t.Errorf("%s：状态 %s 关闭 %q %q", c.name, got.Status, got.ClosedOn, got.CloseReason)
		}
	}
}
