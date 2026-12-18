package today

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------- 聊天条目 ----------

// chatKindByLabel 是 chats.KindLabel 的反查（节点正文以「【等我回复】」开头）。
var chatKindByLabel = map[string]string{
	"决策": "decision", "待办": "todo", "结论": "conclusion", "等我回复": "waiting", "未决问题": "question",
}

var (
	reChatID = regexp.MustCompile(`openChatId=(oc_[A-Za-z0-9]+)`)
	reOwner  = regexp.MustCompile(`（谁做：([^）]*)）$`)
)

// ParseChatNode 把 chats.NodeText 拼出的正文拆回字段：「【类型】正文（谁做：X）｜会话：名（类型）｜时间：…｜相关人：a、b｜关联：…｜链接：…」。
// 节点 id 形如 chat:<日期>:<会话哈希>:<序号>。
func ParseChatNode(id, text string) ChatItem {
	it := ChatItem{ID: id}
	if p := strings.Split(id, ":"); len(p) == 4 {
		it.Date, it.ConvHash = p[1], p[2]
	}
	parts := strings.Split(text, "｜")
	head := parts[0]
	if strings.HasPrefix(head, "【") {
		if end := strings.Index(head, "】"); end > 0 {
			it.Kind = chatKindByLabel[head[len("【"):end]]
			head = head[end+len("】"):]
		}
	}
	if m := reOwner.FindStringSubmatchIndex(head); m != nil {
		it.Owner = head[m[2]:m[3]]
		head = head[:m[0]]
	}
	it.Text = strings.TrimSpace(head)
	for _, p := range parts[1:] {
		k, v, ok := strings.Cut(p, "：")
		if !ok {
			continue
		}
		switch k {
		case "会话":
			it.Conv = v
			if i := strings.LastIndex(v, "（"); i > 0 && strings.HasSuffix(v, "）") {
				it.Conv, it.ConvKind = v[:i], strings.TrimSuffix(v[i+len("（"):], "）")
			}
		case "时间":
			it.Time = v
		case "相关人":
			it.People = splitList(v)
		case "关联":
			it.Refs = splitList(v)
		case "链接":
			it.Link = v
		}
	}
	if m := reChatID.FindStringSubmatch(it.Link); m != nil {
		it.ChatID = m[1]
	}
	return it
}

func splitList(s string) []string {
	var out []string
	for _, x := range strings.Split(s, "、") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// bigrams 是去掉空白与标点后的字二元组集合（中文短句相似度用）。
func bigrams(s string) map[string]bool {
	var rs []rune
	for _, r := range strings.ToLower(s) {
		if r == ' ' || r == '，' || r == '。' || r == '、' || r == '；' || r == '：' || r == ',' || r == '.' {
			continue
		}
		rs = append(rs, r)
	}
	out := map[string]bool{}
	for i := 0; i+1 < len(rs); i++ {
		out[string(rs[i:i+2])] = true
	}
	return out
}

// Similarity 是两句话字二元组的 Jaccard 系数（0~1）。
func Similarity(a, b string) float64 {
	x, y := bigrams(a), bigrams(b)
	if len(x) == 0 || len(y) == 0 {
		return 0
	}
	inter := 0
	for k := range x {
		if y[k] {
			inter++
		}
	}
	return float64(inter) / float64(len(x)+len(y)-inter)
}

// dupThreshold：同会话同类型、相似度到这个值算同一件事（每天重新抽取，措辞会变）。
const dupThreshold = 0.5

// DedupeChat 去掉同一会话、同一类型、说的是同一件事的重复条目，保留最早那天的（等了几天从它算）。
// 输入顺序不限，输出按日期、id 升序。
func DedupeChat(items []ChatItem) []ChatItem {
	sorted := append([]ChatItem(nil), items...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Date != sorted[j].Date {
			return sorted[i].Date < sorted[j].Date
		}
		return sorted[i].ID < sorted[j].ID
	})
	var out []ChatItem
	for _, it := range sorted {
		dup := false
		for _, k := range out {
			if k.ConvHash == it.ConvHash && k.Kind == it.Kind && (k.Text == it.Text || Similarity(k.Text, it.Text) >= dupThreshold) {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, it)
		}
	}
	return out
}

// followThreshold：后续结论 / 决策与待办相似度到这个值，或共享一个关联对象（PR 链接、仓名#N），就标「可能已处理」。
const followThreshold = 0.3

// MarkFollowUp 给 waiting / todo 条目找「之后某天同一会话」的结论或决策；找到就把那条正文记进 FollowUp。
// 只看日期更晚的条目：同一天的结论抽取时模型已经看过（同天已解决的不会被抽成 waiting）。
func MarkFollowUp(items []ChatItem) []ChatItem {
	out := append([]ChatItem(nil), items...)
	for i := range out {
		it := &out[i]
		if it.Kind != "waiting" && it.Kind != "todo" {
			continue
		}
		for _, later := range items {
			if later.ConvHash != it.ConvHash || later.Date <= it.Date || (later.Kind != "conclusion" && later.Kind != "decision") {
				continue
			}
			if Similarity(later.Text, it.Text) >= followThreshold || shareRef(later.Refs, it.Refs) {
				it.FollowUp = later.Date + " " + later.Text
				it.FollowOn = later.Date
				break
			}
		}
	}
	return out
}

func shareRef(a, b []string) bool {
	for _, x := range a {
		if !strings.Contains(x, "#") && !strings.Contains(x, "/pull/") {
			continue // 只认 PR 这类具体对象；「社区推送」这类话题词太宽
		}
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

// ---------- PR 看板 ----------

var rePRLine = regexp.MustCompile(`^\s+(\S+/\S+) #(\d+)\s+(.*?)\s+\|\s*(.*)$`)

// ParsePRBoard 解析 pr-board.py 的文本汇总：「== 我开的 PR」「== 我审过的别人 PR」两节，
// 行格式「  owner/repo #N  状态  | 标题」，第二节是「  owner/repo #N  状态  | 作者 | 标题」。
func ParsePRBoard(text string) []BoardPR {
	var out []BoardPR
	section := ""
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(line, "== 我开的"):
			section = "mine"
			continue
		case strings.HasPrefix(line, "== 我审过"):
			section = "reviewed"
			continue
		case strings.HasPrefix(line, "=="):
			section = ""
			continue
		}
		m := rePRLine.FindStringSubmatch(line)
		if m == nil || section == "" {
			continue
		}
		n, _ := strconv.Atoi(m[2])
		p := BoardPR{Section: section, Repo: m[1], Num: n, Status: strings.TrimSpace(m[3]), Title: strings.TrimSpace(m[4])}
		if section == "reviewed" {
			if a, t, ok := strings.Cut(p.Title, "|"); ok {
				p.Author, p.Title = strings.TrimSpace(a), strings.TrimSpace(t)
			}
		}
		out = append(out, p)
	}
	return out
}

// PRKind 判断一行看板要不要我动手，要就返回细类与中文说明。
// 「等作者…」「等评审」「草稿」都不是我的事（含「已批准，等作者合（有冲突）」——冲突是作者的）。
func PRKind(p BoardPR) (kind, label string, ok bool) {
	s := p.Status
	if p.Section == "requested" {
		return KindPRReview, "请我评审", true
	}
	if strings.Contains(s, "查询失败") {
		return KindPRError, "看板查询失败", true
	}
	if strings.Contains(s, "等作者") || strings.Contains(s, "等评审") || strings.Contains(s, "草稿") {
		return "", "", false
	}
	switch p.Section {
	case "mine":
		switch {
		case strings.Contains(s, "有冲突"):
			return KindPRConflict, "有冲突待我解", true
		case strings.Contains(s, "新反馈"):
			return KindPRFeedback, s, true
		case strings.Contains(s, "可合"):
			return KindPRMerge, "已批准，可合", true
		}
	case "reviewed":
		switch {
		case strings.Contains(s, "待我复核"):
			return KindPRReview, "作者已更新，待我复核", true
		case strings.Contains(s, "未审"):
			return KindPRReview, "还没审", true
		}
	}
	return "", "", false
}

// ---------- 台账 ----------

var (
	reFullDate  = regexp.MustCompile(`(20\d{2})[-/.年](\d{1,2})[-/.月](\d{1,2})`)
	reShortDate = regexp.MustCompile(`(?:^|[^\d.\-/])(\d{2})-(\d{2})(?:[^\d\-]|$)`)
	reCNDate    = regexp.MustCompile(`(?:^|[^\d])(\d{1,2})月(\d{1,2})日`)
	reWaitUser  = regexp.MustCompile(`待用户|待你|等用户`)
	reNothing   = regexp.MustCompile(`(待用户|待你|等用户)[^，。；\n]{0,8}[：:]\s*无`)
	reDoneMark  = regexp.MustCompile(`✅|已完成|已合|~~|原待用户|（旧）|\(旧\)`) // 原待用户 /（旧）= 台账里已被后文取代的待办
)

// LineDate 取一行里的日期：先找带年份的（2026-12-04 / 2026年12月4日），再找 12-04、12月4日。
// 省略年份时取 today 所在年；算出来晚于 today 的照样返回（多半是「12-25 前上线」这种截止日），
// 不退回上一年——是不是要用由调用方定（台账分节只认 ≤ today 的）。没有返回空。
func LineDate(line string, today time.Time) string {
	mk := func(y, m, d int) string {
		if m < 1 || m > 12 || d < 1 || d > 31 {
			return ""
		}
		t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
		if int(t.Month()) != m {
			return ""
		}
		return t.Format(DateLayout)
	}
	if m := reFullDate.FindStringSubmatch(line); m != nil {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if s := mk(y, mo, d); s != "" {
			return s
		}
	}
	if m := reShortDate.FindStringSubmatch(line); m != nil {
		mo, _ := strconv.Atoi(m[1])
		d, _ := strconv.Atoi(m[2])
		if s := mk(today.Year(), mo, d); s != "" {
			return s
		}
	}
	if m := reCNDate.FindStringSubmatch(line); m != nil {
		mo, _ := strconv.Atoi(m[1])
		d, _ := strconv.Atoi(m[2])
		return mk(today.Year(), mo, d)
	}
	return ""
}

// 台账取行的窗口：只看文件里最新日期那段（含前 LedgerWindowDays 天，台账常跨夜记）；
// 最新日期早于 today 往前 LedgerStaleDays 天的整份不看（功能线已停，旧「待用户」多半已过期没人划掉）。
const (
	LedgerWindowDays = 1
	LedgerStaleDays  = 14
)

// LedgerTopic 是台账所在话题名：目录名，文件名不是「台账.md」时带上后缀（台账-ai-employee → 运营分析智能体/台账-ai-employee）。
func LedgerTopic(path string) string {
	dir := filepath.Base(filepath.Dir(path))
	stem := strings.TrimSuffix(filepath.Base(path), ".md")
	if stem == "台账" {
		return dir
	}
	return dir + "/" + stem
}

// ParseLedger 从一份台账里取「待用户 / 待你 / 等用户」行：
//   - 每行的日期 = 上面最近一个带日期的标题行（# 开头）的日期；正文里的日期不算，晚于 today 的标题日期也不算
//   - 只取文件最新日期往前 LedgerWindowDays 天内的行；整份最新日期早于 today-LedgerStaleDays 的返回空（stale=true）
//   - 去掉标题行、已标 ✅ / 已完成 / 已合 / 删除线的行、「待用户定：无」这类空行
//   - 「## 待用户定」标题下的列表项不论有没有关键词都取（模板格式），「- 无」除外
func ParseLedger(path, content string, today time.Time) (lines []LedgerLine, stale bool) {
	raw := strings.Split(content, "\n")
	dates := make([]string, len(raw))
	latest, cur := "", ""
	todayS := today.Format(DateLayout)
	for i, l := range raw {
		// 分节日期只认标题行：正文里的日期多半是截止日 / 引用的旧事（「12-25 前定上线」），
		// 拿它改分节会把整段挪到未来或过去；晚于 today 的标题日期同理不认
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			if d := LineDate(l, today); d != "" && d <= todayS {
				cur = d
			}
		}
		dates[i] = cur
		if cur > latest {
			latest = cur
		}
	}
	if latest == "" || latest < today.AddDate(0, 0, -LedgerStaleDays).Format(DateLayout) {
		return nil, latest != ""
	}
	from := AddDays(latest, -LedgerWindowDays)
	topic := LedgerTopic(path)
	underWait := false
	for i, l := range raw {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "#") {
			underWait = reWaitUser.MatchString(t)
			continue
		}
		if t == "" || dates[i] < from {
			continue
		}
		hit := reWaitUser.MatchString(t)
		if underWait && strings.HasPrefix(t, "- ") {
			hit = true
		}
		if !hit || reDoneMark.MatchString(t) || reNothing.MatchString(t) || t == "- 无" {
			continue
		}
		t = strings.TrimSpace(strings.TrimLeft(t, "-*·> "))
		lines = append(lines, LedgerLine{Path: path, Line: i + 1, Topic: topic, Text: t, Date: dates[i]})
	}
	return lines, false
}

// ---------- 记忆在途 ----------

var reMemLine = regexp.MustCompile(`^- \[([^\]]+)\]\(([^)]+)\)\s*[—-]+\s*(.*)$`)

// ParseMemory 读 MEMORY.md「## 在途状态」一节的索引行（`- [标题](文件) — 描述`），只留描述里含「待」的。
func ParseMemory(content string) []MemoryLine {
	var out []MemoryLine
	in := false
	for i, l := range strings.Split(content, "\n") {
		t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), ">"))
		if strings.HasPrefix(t, "## ") {
			in = strings.Contains(t, "在途状态")
			continue
		}
		if !in {
			continue
		}
		m := reMemLine.FindStringSubmatch(t)
		if m == nil || !strings.Contains(m[3], "待") {
			continue
		}
		out = append(out, MemoryLine{Title: m[1], File: m[2], Desc: strings.TrimSpace(m[3]), Line: i + 1})
	}
	return out
}

// ---------- git ----------

// ParseCommits 解析 `git log --format=%h%x09%s`。
func ParseCommits(out string) []Commit {
	var cs []Commit
	for _, l := range strings.Split(out, "\n") {
		h, s, ok := strings.Cut(strings.TrimSpace(l), "\t")
		if ok && h != "" {
			cs = append(cs, Commit{Hash: h, Subject: s})
		}
	}
	return cs
}

// ---------- 会话 ----------

// UncoveredTodos 是一个会话里没被后文覆盖的待办：同话题在更后的行出现了结论或决策，视为已有下文。
// 会话是分段抽取的，段内看不到后文，这一步补上「早期待办已在后文解决」的过滤。
func UncoveredTodos(items []SessItem) []SessItem {
	var out []SessItem
	for _, t := range items {
		if t.Kind != "todo" {
			continue
		}
		covered := false
		for _, o := range items {
			if (o.Kind == "conclusion" || o.Kind == "decision") && o.Line > t.Line && o.Topic != "" && o.Topic == t.Topic {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, t)
		}
	}
	return out
}

// prURL 是 GitHub PR 链接。
func prURL(repo string, n int) string { return fmt.Sprintf("https://github.com/%s/pull/%d", repo, n) }
