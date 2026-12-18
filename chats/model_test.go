package chats

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

var sh = Location()

func TestYesterdayAndDayWindow(t *testing.T) {
	// UTC 12-17 20:00 = 上海 12-18 04:00 → 昨天是 12-17（按上海日历，不按 UTC）
	now := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	if got := Yesterday(now, sh); got != "2026-12-17" {
		t.Errorf("Yesterday = %s", got)
	}
	// 上海 12-18 00:30 → 昨天 12-17
	if got := Yesterday(time.Date(2026, 12, 18, 0, 30, 0, 0, sh), sh); got != "2026-12-17" {
		t.Errorf("Yesterday 跨零点 = %s", got)
	}
	s, e, err := DayWindow("2026-12-17", sh)
	if err != nil {
		t.Fatal(err)
	}
	if s.Format(time.RFC3339) != "2026-12-17T00:00:00+08:00" || e.Format(time.RFC3339) != "2026-12-18T00:00:00+08:00" {
		t.Errorf("窗口 %s ~ %s", s, e)
	}
	if _, _, err := DayWindow("2026/12/17", sh); err == nil {
		t.Error("非法日期应报错")
	}
	if NextDay("2026-12-31") != "2027-01-01" || NextDay("bad") != "" {
		t.Error("NextDay 跨年或非法输入不对")
	}
}

func TestSinceLast(t *testing.T) {
	now := time.Date(2026, 12, 18, 8, 30, 0, 0, sh) // 昨天 = 12-17
	cases := []struct {
		last          string
		days, skipped []string
	}{
		{"", []string{"2026-12-17"}, nil}, // 首次只跑昨天
		{"2026-12-17", nil, nil},          // 已是最新
		{"2026-12-18", nil, nil},          // 状态比昨天还新（手动 -date 跑过今天）
		{"2026-12-14", []string{"2026-12-15", "2026-12-16", "2026-12-17"}, nil}, // 周一补周末
		{"2026-12-07", []string{"2026-12-11", "2026-12-12", "2026-12-13", "2026-12-14", "2026-12-15", "2026-12-16", "2026-12-17"},
			[]string{"2026-12-08", "2026-12-09", "2026-12-10"}}, // 超 7 天只跑最近 7 天
		{"2026-11-30", []string{"2026-12-11", "2026-12-12", "2026-12-13", "2026-12-14", "2026-12-15", "2026-12-16", "2026-12-17"},
			[]string{"2026-12-01", "2026-12-02", "2026-12-03", "2026-12-04", "2026-12-05", "2026-12-06", "2026-12-07", "2026-12-08", "2026-12-09", "2026-12-10"}}, // 跨月
	}
	for _, c := range cases {
		days, skipped, err := SinceLast(c.last, now, sh, MaxCatchUpDays)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(days, c.days) || !reflect.DeepEqual(skipped, c.skipped) {
			t.Errorf("last=%s: days=%v skipped=%v，期望 %v / %v", c.last, days, skipped, c.days, c.skipped)
		}
	}
	if _, _, err := SinceLast("12-17", now, sh, 7); err == nil {
		t.Error("状态日期非法应报错")
	}
}

func TestExcluded(t *testing.T) {
	ignore := []string{"云服务成本通知", "oc_mute"}
	cases := []struct {
		c    ChatMeta
		skip bool
		why  string
	}{
		{ChatMeta{ID: "oc_1", Name: "包磊的AI秘书", Mode: "p2p", P2PTargetType: "bot"}, true, "机器人单聊"},
		{ChatMeta{ID: "oc_2", Name: "方瑶", Mode: "p2p", P2PTargetType: "user"}, false, ""},
		{ChatMeta{ID: "oc_3", Name: "全员群", Mode: "group"}, true, "全员群"},
		{ChatMeta{ID: "oc_4", Name: "全员群公告", Mode: "group"}, false, ""}, // 精确匹配，不误伤
		{ChatMeta{ID: "oc_5", Name: "云服务成本通知", Mode: "group"}, true, "chat_ignore"},
		{ChatMeta{ID: "oc_mute", Name: "改了名的群", Mode: "group"}, true, "chat_ignore"},
		{ChatMeta{ID: "oc_6", Name: "MyVitals项目群", Mode: "group"}, false, ""},
	}
	for _, c := range cases {
		skip, why := Excluded(c.c, ignore)
		if skip != c.skip || why != c.why {
			t.Errorf("%s: skip=%v why=%s", c.c.Name, skip, why)
		}
	}
}

func TestNormalizeContent(t *testing.T) {
	cases := []struct{ typ, in, want string }{
		{"interactive", "<card title=\"阿里云 · 日报\">\n| 表 | 很长 |", "[卡片] 阿里云 · 日报"},
		{"interactive", "没有标题的卡片\n第二行", "[卡片] 没有标题的卡片"},
		{"file", `<file key="file_v3_x" name="backend-issues.md"/>`, "[文件] backend-issues.md"},
		{"image", "[Image: img_v3_x]", "[图片]"},
		{"post", "[Image: img_v3_y]\n两天跑了这么多", "[图片] / 两天跑了这么多"},
		{"text", "@李凯涛 有评审意见了", "@李凯涛 有评审意见了"},
		{"merge_forward", "xxx", "[合并转发]"},
	}
	for _, c := range cases {
		if got := NormalizeContent(c.typ, c.in); got != c.want {
			t.Errorf("%s %q → %q，期望 %q", c.typ, c.in, got, c.want)
		}
	}
	long := NormalizeContent("text", strings.Repeat("日志", 1000))
	if n := len([]rune(long)); n != maxContentRunes+1 || !strings.HasSuffix(long, "…") {
		t.Errorf("长文应截到 %d 字加省略号，实际 %d", maxContentRunes, n)
	}
}

func msgs(n int) []Message {
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, sh)
	var out []Message
	for i := 0; i < n; i++ {
		out = append(out, Message{Time: base.Add(time.Duration(i) * time.Minute), Sender: "方瑶", SenderType: "user", Content: "m" + string(rune('a'+i%26))})
	}
	return out
}

func TestCapLatestAndTranscript(t *testing.T) {
	all := msgs(450)
	kept, dropped := CapLatest(all, MaxMsgsPerConv)
	if len(kept) != 400 || dropped != 50 || !kept[0].Time.Equal(all[50].Time) || !kept[399].Time.Equal(all[449].Time) {
		t.Fatalf("应保留最近 400 条：len=%d dropped=%d", len(kept), dropped)
	}
	if k, d := CapLatest(all[:3], 400); len(k) != 3 || d != 0 {
		t.Error("不超限不应截")
	}

	c := &Conv{Name: "vela开发群", Kind: "飞书群", Date: "2026-12-17", Dropped: 50, Msgs: []Message{
		{Time: time.Date(2026, 12, 17, 9, 0, 0, 0, sh), Sender: "晨会助手", SenderType: "app", Content: "[卡片] 今日晨会"},
		{Time: time.Date(2026, 12, 17, 10, 5, 0, 0, sh), Sender: "方瑶", SenderType: "user", Content: "[文件] backend-issues.md"},
		{Time: time.Date(2026, 12, 17, 10, 6, 0, 0, sh), Sender: "", SenderType: "app", Content: "部署完成"},
	}}
	got := Transcript(c)
	for _, want := range []string{
		"会话：vela开发群（飞书群）\n日期：2026-12-17\n",
		"超过 400 条，只保留最近 400 条，更早的至少 50 条未读",
		"[M1] 09:00 晨会助手（机器人）: [卡片] 今日晨会\n",
		"[M2] 10:05 方瑶: [文件] backend-issues.md\n",
		"[M3] 10:06 机器人: 部署完成\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("精简稿缺 %q：\n%s", want, got)
		}
	}
	if AllBots(c) {
		t.Error("有真人消息不算全机器人")
	}
	c.Msgs = c.Msgs[2:]
	if !AllBots(c) {
		t.Error("只剩机器人消息应判全机器人")
	}

	in := &Conv{Name: "微信-张三", Kind: "微信", Date: "2026-12-17", Raw: "张三 10:00\n接口好了吗"}
	if got := Transcript(in); !strings.HasSuffix(got, "\n\n张三 10:00\n接口好了吗\n") || strings.Contains(got, "[M") {
		t.Errorf("收件箱应原样附上、不编号：\n%s", got)
	}
}

func TestInboxDate(t *testing.T) {
	mtime := time.Date(2026, 12, 16, 23, 0, 0, 0, time.UTC) // 上海 12-17 07:00
	cases := []struct{ base, date, name string }{
		{"2026-12-17-微信-张三.txt", "2026-12-17", "微信-张三"},
		{"钉钉-测试群-2026-12-15.md", "2026-12-15", "钉钉-测试群"},
		{"20261214 微信 李四.txt", "2026-12-14", "微信 李四"},
		{"2026年12月3日 钉钉.txt", "2026-12-03", "钉钉"},
		{"微信-张三.txt", "2026-12-17", "微信-张三"},                 // 无日期 → 修改日（上海时区）
		{"2026-13-45-微信.txt", "2026-12-17", "2026-13-45-微信"}, // 非法日期 → 修改日
		{"2026-12-17.txt", "2026-12-17", "2026-12-17"},       // 只有日期 → 会话名退回文件名
	}
	for _, c := range cases {
		d, n := InboxDate(c.base, mtime, sh)
		if d != c.date || n != c.name {
			t.Errorf("%s → %s / %s，期望 %s / %s", c.base, d, n, c.date, c.name)
		}
	}
	if InboxKind("微信-张三") != "微信" || InboxKind("钉钉群") != "钉钉" || InboxKind("会议纪要") != "收件箱" {
		t.Error("InboxKind 不对")
	}
}

func TestParsePRRefs(t *testing.T) {
	got := ParsePRRefs("#123", "v5-console#45", "MyVitals/ai-employee#7", "https://github.com/MyVitals/ihealth-vela-backend-kit/pull/31",
		"看下 PR 88 和 PR#123", "重复 #123")
	want := []PRRef{{"", 123}, {"v5-console", 45}, {"MyVitals/ai-employee", 7}, {"MyVitals/ihealth-vela-backend-kit", 31}, {"", 88}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
	if got := ParsePRRefs("推送 payload v2", "#0"); len(got) != 0 {
		t.Errorf("无 PR 号不应解析出：%v", got)
	}
}

func TestShouldAdvance(t *testing.T) {
	const today = "2026-12-18"
	cases := []struct {
		name                string
		day, expect         string
		dayOK, prevOK, want bool
		note                string
	}{
		{"连续的昨天", "2026-12-17", "2026-12-17", true, true, true, ""},
		{"首次运行无状态", "2026-12-17", "", true, true, true, ""},
		{"今天：当天没过完", "2026-12-18", "2026-12-18", true, true, false, "今天或以后"},
		{"今天且无状态", "2026-12-18", "", true, true, false, "今天或以后"},
		{"未来", "2026-12-20", "2026-12-20", true, true, false, "今天或以后"},
		{"跳号：补更早的一天", "2026-12-10", "2026-12-17", true, true, false, "不连续"},
		{"跳号：越过中间", "2026-12-17", "2026-12-15", true, true, false, "不连续"},
		{"这天失败", "2026-12-17", "2026-12-17", false, true, false, ""},
		{"前面的日子失败", "2026-12-17", "2026-12-17", true, false, false, ""},
	}
	for _, c := range cases {
		got, note := ShouldAdvance(c.day, c.expect, today, c.dayOK, c.prevOK)
		if got != c.want || (c.note == "" && note != "") || (c.note != "" && !strings.Contains(note, c.note)) {
			t.Errorf("%s：ShouldAdvance=%v note=%q，想要 %v / %q", c.name, got, note, c.want, c.note)
		}
	}
	if got := Today(time.Date(2026, 12, 17, 17, 0, 0, 0, time.UTC), Location()); got != "2026-12-18" {
		t.Errorf("Today 按上海时区：%s", got)
	}
}
