// Package chats 把每天的工作聊天（飞书自动拉取；微信、钉钉由用户放进收件箱目录）抽成
// 决策 / 待办 / 结论 / 等我回复 / 未决问题条目，入图并写一份对照在途工作的日报。
//
// 图里不存聊天全文：节点只有抽取条目 + 会话名 + 日期 + 原消息链接。
package chats

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// DateLayout 是日期参数、来源名、状态文件里统一的日期格式。
const DateLayout = "2006-01-02"

// MaxMsgsPerConv 是单会话单日最多读的消息数，超出只取最近这些（防一个刷屏群吃掉全部预算）。
const MaxMsgsPerConv = 400

// MaxCatchUpDays 是 -since-last 一次最多补跑的天数。
const MaxCatchUpDays = 7

// Location 返回日期口径的时区（本机工作时区 Asia/Shanghai；时区库缺失时退回固定 +08:00）。
func Location() *time.Location {
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return loc
	}
	return time.FixedZone("CST", 8*3600)
}

// Yesterday 是 now 在 loc 时区里的前一天。
func Yesterday(now time.Time, loc *time.Location) string {
	return now.In(loc).AddDate(0, 0, -1).Format(DateLayout)
}

// Today 是 now 在 loc 时区里的日期。
func Today(now time.Time, loc *time.Location) string {
	return now.In(loc).Format(DateLayout)
}

// ShouldAdvance 判断处理完 day 之后能否把状态里的「上次成功」推进到 day。
// expect 是下一个该成功的日期（空 = 还没有状态，从哪天起步都行）；today 是今天（Asia/Shanghai）；
// dayOK = 这天没有会话失败；prevOK = 本次运行里排在前面的日子都成功了。note 非空时要打印给用户。
//
// 只按日期连续推进：中途失败、跳着跑（-date 补更早或更晚的某天）都不推进，-since-last 才不会越过没处理完的日子。
// 今天及以后的日子还没过完，推进了会让当天后半天的消息永远没人处理，所以也不推进。
func ShouldAdvance(day, expect, today string, dayOK, prevOK bool) (bool, string) {
	switch {
	case !dayOK || !prevOK:
		return false, ""
	case day >= today:
		return false, fmt.Sprintf("%s 是今天或以后，当天还没过完，不推进状态（之后 -since-last 会重跑这天）", day)
	case expect != "" && day != expect:
		return false, fmt.Sprintf("%s 与上次成功的日期不连续（下一个应是 %s），不推进状态", day, expect)
	}
	return true, ""
}

// NextDay 是 YYYY-MM-DD 的下一天；格式不对返回空串。
func NextDay(date string) string {
	d, err := time.Parse(DateLayout, date)
	if err != nil {
		return ""
	}
	return d.AddDate(0, 0, 1).Format(DateLayout)
}

// DayWindow 返回某日在 loc 时区的 [00:00, 次日 00:00) 窗口。
func DayWindow(date string, loc *time.Location) (start, end time.Time, err error) {
	d, err := time.ParseInLocation(DateLayout, date, loc)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("日期 %q 不是 YYYY-MM-DD: %w", date, err)
	}
	return d, d.AddDate(0, 0, 1), nil
}

// SinceLast 算 -since-last 要跑的日期：从 last 的下一天到昨天，升序。
// 超过 max 天时只跑最近 max 天（日报看的是近况），更早的放进 skipped 由调用方提示用 -date 单独补。
// last 为空（首次运行）只跑昨天；last 已是昨天或更晚则无事可做。
func SinceLast(last string, now time.Time, loc *time.Location, max int) (days, skipped []string, err error) {
	y := Yesterday(now, loc)
	if last == "" {
		return []string{y}, nil, nil
	}
	l, err := time.ParseInLocation(DateLayout, last, loc)
	if err != nil {
		return nil, nil, fmt.Errorf("状态文件里的日期 %q 无效: %w", last, err)
	}
	yd, _ := time.ParseInLocation(DateLayout, y, loc)
	for d := l.AddDate(0, 0, 1); !d.After(yd); d = d.AddDate(0, 0, 1) {
		days = append(days, d.Format(DateLayout))
	}
	if max > 0 && len(days) > max {
		skipped = days[:len(days)-max]
		days = days[len(days)-max:]
	}
	return days, skipped, nil
}

// ChatMeta 是飞书会话列表里的一项。
type ChatMeta struct {
	ID            string `json:"chat_id"`
	Name          string `json:"name"`
	Mode          string `json:"chat_mode"`       // group / p2p
	P2PTargetType string `json:"p2p_target_type"` // p2p 时：user / bot
}

// Excluded 判断一个会话是否不读：机器人单聊、「全员群」、people.yaml 的 chat_ignore（按会话名或 chat_id 精确匹配）。
func Excluded(c ChatMeta, ignore []string) (bool, string) {
	if c.Mode == "p2p" && c.P2PTargetType == "bot" {
		return true, "机器人单聊"
	}
	if strings.TrimSpace(c.Name) == "全员群" {
		return true, "全员群"
	}
	for _, ig := range ignore {
		ig = strings.TrimSpace(ig)
		if ig != "" && (ig == c.ID || ig == strings.TrimSpace(c.Name)) {
			return true, "chat_ignore"
		}
	}
	return false, ""
}

// Message 是一条已归一的聊天消息。
type Message struct {
	Time       time.Time
	Sender     string
	SenderType string // user / app …；收件箱文本没有逐条消息
	MsgType    string
	Content    string // 已归一：卡片 / 文件只留标题
	Link       string // 飞书 message_app_link（定位到这条消息）
}

// Conv 是「一个会话 × 一天」的抽取单元。
type Conv struct {
	Key     string // 稳定标识：飞书 chat_id；收件箱 inbox:<文件名>
	Name    string
	Kind    string // 展示用：飞书群 / 飞书单聊 / 微信 / 钉钉 / 收件箱
	Date    string
	Msgs    []Message // 飞书
	Raw     string    // 收件箱文本
	Dropped int       // 因上限被截掉的消息数（下限）或字符数
	File    string    // 收件箱：归档后的路径（日报链接用）
	src     string    // 收件箱：当前路径（处理成功后从这里移走）
}

// Hash8 是会话标识的短哈希，用于节点 id（不把 chat_id 原样暴露进 id）。
func Hash8(key string) string {
	h := sha1.Sum([]byte(key))
	return hex.EncodeToString(h[:])[:8]
}

var (
	reFileName  = regexp.MustCompile(`name="([^"]*)"`)
	reCardTitle = regexp.MustCompile(`<card title="([^"]*)"`)
	reImage     = regexp.MustCompile(`\[Image: [^\]]*\]`)
)

// maxContentRunes 是单条消息进精简稿的上限（贴大段日志 / 代码时截断）。
const maxContentRunes = 600

// NormalizeContent 把飞书消息正文归一成精简稿里的一行：卡片 / 文件只留标题，图片只留占位，长文截断。
func NormalizeContent(msgType, content string) string {
	switch msgType {
	case "image":
		return "[图片]"
	case "file":
		if m := reFileName.FindStringSubmatch(content); m != nil {
			return "[文件] " + m[1]
		}
		return "[文件]"
	case "interactive":
		if m := reCardTitle.FindStringSubmatch(content); m != nil && m[1] != "" {
			return "[卡片] " + m[1]
		}
		first, _, _ := strings.Cut(strings.TrimSpace(content), "\n")
		return "[卡片] " + truncRunes(first, 60)
	case "audio":
		return "[语音]"
	case "media":
		return "[视频]"
	case "sticker":
		return "[表情]"
	case "merge_forward":
		return "[合并转发]"
	case "share_chat", "share_user":
		return "[分享]"
	}
	s := reImage.ReplaceAllString(content, "[图片]")
	s = strings.Join(strings.Fields(strings.ReplaceAll(s, "\n", " / ")), " ")
	return truncRunes(s, maxContentRunes)
}

func truncRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// CapLatest 只保留按时间升序排列的消息里最近 max 条，返回被丢掉的条数。
func CapLatest(msgs []Message, max int) ([]Message, int) {
	if max <= 0 || len(msgs) <= max {
		return msgs, 0
	}
	return msgs[len(msgs)-max:], len(msgs) - max
}

// AllBots 判断会话当天是否全是机器人 / 应用发的消息（晨会提醒、账单日报这类群），全是就不调模型。
func AllBots(c *Conv) bool {
	if len(c.Msgs) == 0 {
		return false
	}
	for _, m := range c.Msgs {
		if m.SenderType == "user" {
			return false
		}
	}
	return true
}

// SenderLabel 是精简稿里的发言人：机器人标出来，帮模型跳过通知类消息。
func SenderLabel(m Message) string {
	name := m.Sender
	if m.SenderType != "" && m.SenderType != "user" {
		if name == "" {
			return "机器人"
		}
		return name + "（机器人）"
	}
	if name == "" {
		return "未知"
	}
	return name
}

// Transcript 拼一个「会话 × 日」的精简稿：飞书逐条编号 [M序号]，收件箱原样附上。
func Transcript(c *Conv) string {
	var b strings.Builder
	fmt.Fprintf(&b, "会话：%s（%s）\n日期：%s\n", c.Name, c.Kind, c.Date)
	if c.Dropped > 0 {
		if c.Raw != "" {
			fmt.Fprintf(&b, "（原文过长，只保留末尾部分，前面截掉约 %d 字）\n", c.Dropped)
		} else {
			fmt.Fprintf(&b, "（当天消息超过 %d 条，只保留最近 %d 条，更早的至少 %d 条未读）\n", MaxMsgsPerConv, MaxMsgsPerConv, c.Dropped)
		}
	}
	b.WriteString("\n")
	if c.Raw != "" {
		b.WriteString(c.Raw)
		if !strings.HasSuffix(c.Raw, "\n") {
			b.WriteString("\n")
		}
		return b.String()
	}
	for i, m := range c.Msgs {
		fmt.Fprintf(&b, "[M%d] %s %s: %s\n", i+1, m.Time.Format("15:04"), SenderLabel(m), m.Content)
	}
	return b.String()
}

var reInboxDate = regexp.MustCompile(`(20\d{2})[-_.年]?(\d{1,2})[-_.月]?(\d{1,2})日?`)

// InboxDate 从收件箱文件名取日期与会话名（如 2026-12-17-微信-张三.txt → 2026-12-17、微信-张三）；
// 文件名里没有有效日期就用修改时间所在日。
func InboxDate(base string, mtime time.Time, loc *time.Location) (date, name string) {
	stem := strings.TrimSuffix(base, extOf(base))
	if m := reInboxDate.FindStringSubmatchIndex(stem); m != nil {
		y, _ := strconv.Atoi(stem[m[2]:m[3]])
		mo, _ := strconv.Atoi(stem[m[4]:m[5]])
		d, _ := strconv.Atoi(stem[m[6]:m[7]])
		t := time.Date(y, time.Month(mo), d, 0, 0, 0, 0, loc)
		if t.Year() == y && int(t.Month()) == mo && t.Day() == d {
			name = strings.Trim(stem[:m[0]]+" "+stem[m[1]:], " -_.")
			if name == "" {
				name = stem
			}
			return t.Format(DateLayout), name
		}
	}
	return mtime.In(loc).Format(DateLayout), stem
}

func extOf(base string) string {
	if i := strings.LastIndexByte(base, '.'); i > 0 {
		return base[i:]
	}
	return ""
}

// InboxKind 按会话名猜来源工具（文件名里带「微信」「钉钉」）。
func InboxKind(name string) string {
	switch {
	case strings.Contains(name, "微信"):
		return "微信"
	case strings.Contains(name, "钉钉"):
		return "钉钉"
	}
	return "收件箱"
}

// PRRef 是一处 PR 引用；Repo 为空表示只写了 #N。
type PRRef struct {
	Repo string
	Num  int
}

var (
	rePRURL  = regexp.MustCompile(`github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/pull/(\d+)`)
	rePRHash = regexp.MustCompile(`(?:([A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)?))?#(\d+)`)
	rePRWord = regexp.MustCompile(`(?i)\bPR\s*(\d+)`)
)

// ParsePRRefs 从 refs / 正文里解析 PR 引用：GitHub PR 链接、仓名#N、owner/仓名#N、#N、PR N。按出现顺序去重。
func ParsePRRefs(texts ...string) []PRRef {
	var out []PRRef
	seen := map[PRRef]bool{}
	add := func(repo, num string) {
		n, err := strconv.Atoi(num)
		if err != nil || n <= 0 {
			return
		}
		r := PRRef{Repo: repo, Num: n}
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	for _, t := range texts {
		rest := t
		for _, m := range rePRURL.FindAllStringSubmatch(t, -1) {
			add(m[1], m[2])
		}
		rest = rePRURL.ReplaceAllString(rest, " ")
		for _, m := range rePRHash.FindAllStringSubmatch(rest, -1) {
			repo := m[1]
			if strings.EqualFold(repo, "PR") {
				repo = "" // 「PR#123」是写法不是仓名
			}
			add(repo, m[2])
		}
		rest = rePRHash.ReplaceAllString(rest, " ")
		for _, m := range rePRWord.FindAllStringSubmatch(rest, -1) {
			add("", m[1])
		}
	}
	return out
}
