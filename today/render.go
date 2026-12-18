package today

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// 日报节名（JSON 的 section 字段用英文键）。
const (
	SecWaiting  = "waiting"
	SecTop      = "top"
	SecTodo     = "todo"
	SecProgress = "progress"
	SecDecide   = "decide"
	SecPeople   = "people"
	SecClosed   = "closed" // 昨天关掉的事项
)

// Report 是一天清单的全部内容。
type Report struct {
	Date      string
	Weekday   string
	Cands     []Candidate
	Top       []Pick
	RankBy    string // 「模型 xxx」「模型 xxx（缓存）」「规则（模型失败：…）」
	Yesterday string
	Progress  *Progress
	ChatDone  []ChatItem // 昨日进度里「聊天里看起来已处理的」
	ChatDecid []ChatItem // 昨日进度里「昨天聊天里定下的」
	NewPeople []PersonStat
	TopPeople []PersonStat
	Statuses  []SourceStatus
	CostUSD   float64
	Items     map[string]ItemView // 候选 Key → 所属事项（没跟踪事项时为空）
	Closed    []ItemView          // 本次关掉的事项
}

// JSONItem 是给飞书推送用的一条。
type JSONItem struct {
	ID         int      `json:"id"`
	Section    string   `json:"section"`
	Title      string   `json:"title"`
	Why        string   `json:"why"`
	NextAction string   `json:"next_action"`
	Links      []string `json:"links"`
	People     []string `json:"people"`
	Sources    []string `json:"sources,omitempty"`   // 跨来源合并后的全部来源
	Also       []string `json:"also,omitempty"`      // 合并进来的其它来源条目
	ItemID     string   `json:"item_id,omitempty"`   // 跨天事项编号（it-0001）
	Opened     string   `json:"opened,omitempty"`    // 事项首次出现日期
	DaysOpen   *int     `json:"days_open,omitempty"` // 已挂天数（自然日，Asia/Shanghai）
	Status     string   `json:"status,omitempty"`    // 新来的 / 等我 / 等别人 / 在做 / 已完成
}

// JSONSummary 给飞书早报卡片：各节条数 + 别人在等我的总件数（含已并进建议先做、第 1 节只剩一行指过去的那些）。
type JSONSummary struct {
	WaitingTotal int            `json:"waiting_total"`
	WaitingInTop []string       `json:"waiting_in_top"` // 已列进建议先做的等待项里等我的人（每件一个，多人用「、」连）
	Counts       map[string]int `json:"counts"`         // 节键（waiting/top/todo/progress/decide/people/closed）→ 条数（不受单节展示上限截断）
}

// SectionCounts 是各节条数（Run 打印的统计与 JSON summary 同一口径）。
func SectionCounts(l Layout, r Report) map[string]int {
	return map[string]int{
		SecWaiting: len(l.Waiting) + len(l.WaitingInTop), SecTop: len(l.Top), SecTodo: groupCount(l.Todo), SecDecide: groupCount(l.Decide),
		SecProgress: progressCount(r.Progress) + len(r.ChatDone) + len(r.ChatDecid), SecPeople: len(r.NewPeople),
		SecClosed: len(r.Closed),
	}
}

// JSONReport 是 JSON 文件的结构。
type JSONReport struct {
	Date    string         `json:"date"`
	RankBy  string         `json:"rank_by"`
	Summary JSONSummary    `json:"summary"`
	Items   []JSONItem     `json:"items"`
	Sources []SourceStatus `json:"sources"`
	CostUSD float64        `json:"cost_usd"`
}

// Layout 把候选分进各节：别人在等我（全列，按等待天数降序）/ 建议先做 / 其余待办（不含前两节）/ 等我拍板（不含建议先做）。
type Layout struct {
	Waiting      []Candidate // 不含已进建议先做的
	WaitingInTop []Candidate // 别人在等我、但已列进建议先做的（第 1 节只写一行指过去，不重复）
	Top          []Candidate // 与 Report.Top 同序
	Todo         map[string][]Candidate
	Decide       map[string][]Candidate
}

// TodoGroups / DecideGroups 是两节里分组的固定顺序。
var (
	TodoGroups   = []string{SrcChat, SrcPR, SrcSession}
	DecideGroups = []string{SrcLedger, SrcMemory}
)

// MakeLayout 分节。每条候选只出现在一节：建议先做 > 别人在等我 > 其余待办 > 等我拍板。
func MakeLayout(cands []Candidate, top []Pick) Layout {
	byKey := map[string]Candidate{}
	for _, c := range cands {
		byKey[c.Key] = c
	}
	inTop := map[string]bool{}
	l := Layout{Todo: map[string][]Candidate{}, Decide: map[string][]Candidate{}}
	for _, p := range top {
		if c, ok := byKey[p.ID]; ok {
			inTop[p.ID] = true
			l.Top = append(l.Top, c)
		}
	}
	for _, c := range RuleRank(cands) {
		switch {
		case inTop[c.Key]:
			if c.Waiting {
				l.WaitingInTop = append(l.WaitingInTop, c)
			}
		case c.Waiting:
			l.Waiting = append(l.Waiting, c)
		case c.Decision:
			l.Decide[c.Source] = append(l.Decide[c.Source], c)
		default:
			l.Todo[c.Source] = append(l.Todo[c.Source], c)
		}
	}
	// 「别人在等我」按等了几天排，久的在前；可能已处理的沉底
	sortStable(l.Waiting, func(a, b Candidate) bool {
		if (a.FollowUp == "") != (b.FollowUp == "") {
			return a.FollowUp == ""
		}
		return a.Days > b.Days
	})
	return l
}

func sortStable(cs []Candidate, less func(a, b Candidate) bool) {
	for i := 1; i < len(cs); i++ {
		for j := i; j > 0 && less(cs[j], cs[j-1]); j-- {
			cs[j], cs[j-1] = cs[j-1], cs[j]
		}
	}
}

// 单节最多列几条（多出的写「另有 N 条」）。
const (
	maxPerGroup = 12
	maxLedger   = 15
)

// Render 渲染 Markdown 日报与 JSON。
func Render(r Report) (string, []byte) {
	l := MakeLayout(r.Cands, r.Top)
	var b strings.Builder
	var items []JSONItem
	add := func(sec string, c Candidate, why, next string) int {
		var links, ppl []string
		for _, k := range c.Links {
			links = append(links, k.URL)
		}
		ppl = append(ppl, c.Who...)
		srcs := c.Sources
		if len(srcs) == 0 {
			srcs = []string{c.Source}
		}
		ji := JSONItem{ID: len(items) + 1, Section: sec, Title: c.Title, Why: why, NextAction: next,
			Links: nonNil(links), People: nonNil(ppl), Sources: srcs, Also: c.Also}
		if v, ok := r.Items[c.Key]; ok {
			setItem(&ji, v)
		}
		items = append(items, ji)
		return len(items)
	}
	itemSuf := func(c Candidate) string {
		if v, ok := r.Items[c.Key]; ok {
			return itemSuffix(v)
		}
		return ""
	}

	decideN := 0
	for _, g := range DecideGroups {
		decideN += len(l.Decide[g])
	}
	commits := 0
	merged := 0
	if r.Progress != nil {
		for _, rp := range r.Progress.Repos {
			commits += len(rp.Commits)
		}
		merged = len(r.Progress.Merged)
	}
	fmt.Fprintf(&b, "# 今日工作 %s %s\n\n", r.Date, r.Weekday)
	fmt.Fprintf(&b, "- 别人在等你 %d 件，建议先做 %d 件，挂着等你拍板 %d 件；昨天提交 %d 次、合并 PR %d 个\n",
		len(l.Waiting)+len(l.WaitingInTop), len(l.Top), decideN, commits, merged)
	fmt.Fprintf(&b, "- 由 `kg today` 生成，排序：%s；只含抽取条目，不含聊天原文\n", r.RankBy)

	b.WriteString("\n## 1. 别人在等我\n\n")
	if len(l.Waiting)+len(l.WaitingInTop) == 0 {
		b.WriteString("- 今天没有等你的事\n")
	}
	for _, c := range l.Waiting {
		_, why := RuleScore(c)
		add(SecWaiting, c, why, DefaultNext(c))
		b.WriteString(strings.TrimSuffix(waitingLine(c), "\n") + itemSuf(c) + "\n")
	}
	if len(l.WaitingInTop) > 0 {
		var ws []string
		for _, c := range l.WaitingInTop {
			ws = append(ws, whoText(c.Who, "有人"))
		}
		fmt.Fprintf(&b, "- 另有 %d 件已列进「建议先做」：%s 在等\n", len(l.WaitingInTop), strings.Join(ws, "、"))
	}

	b.WriteString("\n## 2. 建议先做\n\n")
	if len(l.Top) == 0 {
		b.WriteString("- 今天没有要优先处理的事\n")
	}
	byKey := map[string]Candidate{}
	for _, c := range r.Cands {
		byKey[c.Key] = c
	}
	n := 0
	for _, p := range r.Top {
		c, ok := byKey[p.ID]
		if !ok {
			continue
		}
		n++
		add(SecTop, c, p.Why, p.Next)
		fmt.Fprintf(&b, "%d. %s%s\n   - 为什么：%s\n   - 下一步：%s%s\n", n, Trunc(c.Title, 100), itemSuf(c), p.Why, p.Next, linkSuffix(c))
		if len(c.Also) > 0 {
			fmt.Fprintf(&b, "   - 同一件事还见于：%s\n", strings.Join(c.Also, "；"))
		}
	}

	b.WriteString("\n## 3. 其余待办\n")
	empty := true
	for _, g := range TodoGroups {
		cs := l.Todo[g]
		if len(cs) == 0 {
			continue
		}
		empty = false
		fmt.Fprintf(&b, "\n### %s（%d）\n\n", g, len(cs))
		for i, c := range cs {
			if i == maxPerGroup {
				fmt.Fprintf(&b, "- 另有 %d 条未列\n", len(cs)-maxPerGroup)
				break
			}
			_, why := RuleScore(c)
			add(SecTodo, c, why, DefaultNext(c))
			b.WriteString(strings.TrimSuffix(todoLine(c), "\n") + itemSuf(c) + "\n")
		}
	}
	if empty {
		b.WriteString("\n- 无\n")
	}

	fmt.Fprintf(&b, "\n## 4. 昨日进度（%s）\n\n", r.Yesterday)
	progEmpty := true
	if r.Progress != nil {
		for _, rp := range r.Progress.Repos {
			progEmpty = false
			var subj []string
			for i, c := range rp.Commits {
				if i == 4 {
					subj = append(subj, fmt.Sprintf("等 %d 条", len(rp.Commits)))
					break
				}
				subj = append(subj, Trunc(c.Subject, 40))
			}
			fmt.Fprintf(&b, "- %s 提交 %d 次：%s\n", rp.Repo, len(rp.Commits), strings.Join(subj, "；"))
			items = append(items, JSONItem{ID: len(items) + 1, Section: SecProgress, Title: fmt.Sprintf("%s 提交 %d 次", rp.Repo, len(rp.Commits)),
				Links: []string{}, People: []string{}})
		}
		for _, m := range r.Progress.Merged {
			progEmpty = false
			fmt.Fprintf(&b, "- 合并 [%s#%d](%s) %s\n", shortRepo(m.Repo), m.Num, m.URL, Trunc(m.Title, 60))
			items = append(items, JSONItem{ID: len(items) + 1, Section: SecProgress, Title: fmt.Sprintf("合并 %s#%d %s", shortRepo(m.Repo), m.Num, m.Title),
				Links: []string{m.URL}, People: []string{}})
		}
	}
	for _, it := range r.ChatDone {
		progEmpty = false
		fmt.Fprintf(&b, "- 聊天里看起来已处理：%s（%s）· 依据：%s\n", Trunc(it.Text, 60), it.Conv, Trunc(it.FollowUp, 60))
		items = append(items, JSONItem{ID: len(items) + 1, Section: SecProgress, Title: "已处理：" + it.Text, Why: "依据：" + it.FollowUp,
			Links: nonNil(linkList(it.Link)), People: nonNil(it.People)})
	}
	for _, it := range r.ChatDecid {
		progEmpty = false
		fmt.Fprintf(&b, "- 聊天里定下：%s（%s）\n", Trunc(it.Text, 80), it.Conv)
		items = append(items, JSONItem{ID: len(items) + 1, Section: SecProgress, Title: "定下：" + it.Text,
			Links: nonNil(linkList(it.Link)), People: nonNil(it.People)})
	}
	if progEmpty {
		b.WriteString("- 昨天没有查到提交、合并或聊天结论\n")
	}

	b.WriteString("\n## 5. 挂着等我拍板\n")
	if decideN == 0 {
		b.WriteString("\n- 无\n")
	}
	for _, g := range DecideGroups {
		cs := l.Decide[g]
		if len(cs) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n### %s（%d）\n\n", g, len(cs))
		limit := maxPerGroup
		if g == SrcLedger {
			limit = maxLedger
		}
		for i, c := range cs {
			if i == limit {
				fmt.Fprintf(&b, "- 另有 %d 条未列\n", len(cs)-limit)
				break
			}
			add(SecDecide, c, "等我拍板", DefaultNext(c))
			date := ""
			if c.Since != "" {
				date = c.Since[5:] + " "
			}
			fmt.Fprintf(&b, "- 【%s】%s%s%s%s%s\n", c.Where, date, Trunc(c.Title, 120), linkSuffix(c), alsoSuffix(c), itemSuf(c))
		}
	}

	b.WriteString("\n## 6. 人员动态（近 7 天）\n\n")
	if len(r.NewPeople) == 0 {
		b.WriteString("- 新出现的人：无（不在名单、出现 ≥2 次的才列）\n")
	}
	for _, p := range r.NewPeople {
		role := p.Role
		if role == "" {
			role = "看不出"
		}
		groups := "—"
		if len(p.Groups) > 0 {
			groups = strings.Join(p.Groups, "、")
		}
		fmt.Fprintf(&b, "- 新人员 %s · 群：%s · 条目里提到 %d 次 · 角色（推断）：%s\n", p.Name, groups, p.Mentions, role)
		items = append(items, JSONItem{ID: len(items) + 1, Section: SecPeople, Title: "新人员 " + p.Name,
			Why: "角色（推断）：" + role, NextAction: "确认后补进 people.yaml", Links: []string{}, People: []string{p.Name}})
	}
	if len(r.TopPeople) > 0 {
		var ps []string
		for _, p := range r.TopPeople {
			ps = append(ps, fmt.Sprintf("%s %d", p.Name, p.Mentions))
		}
		fmt.Fprintf(&b, "- 名单内互动 Top（条目数）：%s\n", strings.Join(ps, "、"))
	}

	b.WriteString("\n## 7. 昨天关掉的\n\n")
	if len(r.Closed) == 0 {
		b.WriteString("- 无\n")
	}
	for _, v := range r.Closed {
		var links []string
		for _, l := range v.Links {
			links = append(links, l.URL)
		}
		fmt.Fprintf(&b, "- %s %s · 挂了 %d 天 · %s%s\n", v.ID, Trunc(v.Title, 100), v.Days, v.CloseReason, linkSuffix(Candidate{Links: v.Links}))
		ji := JSONItem{ID: len(items) + 1, Section: SecClosed, Title: v.Title, Why: "关闭原因：" + v.CloseReason,
			Links: nonNil(links), People: nonNil(append([]string(nil), v.Who...))}
		setItem(&ji, v)
		items = append(items, ji)
	}

	b.WriteString("\n## 数据源状态\n\n")
	for _, s := range r.Statuses {
		st := "成功"
		if !s.OK {
			st = "失败"
		}
		note := ""
		if s.Note != "" {
			note = "；" + s.Note
		}
		fmt.Fprintf(&b, "- %s：%s，%d 条%s\n", s.Name, st, s.Count, note)
	}
	if r.CostUSD > 0 {
		fmt.Fprintf(&b, "- 模型花费：$%.2f\n", r.CostUSD)
	}

	sum := JSONSummary{WaitingTotal: len(l.Waiting) + len(l.WaitingInTop), WaitingInTop: []string{}, Counts: SectionCounts(l, r)}
	for _, c := range l.WaitingInTop {
		sum.WaitingInTop = append(sum.WaitingInTop, whoText(c.Who, "有人"))
	}
	js, _ := json.MarshalIndent(JSONReport{Date: r.Date, RankBy: r.RankBy, Summary: sum, Items: nonNilItems(items), Sources: r.Statuses, CostUSD: r.CostUSD}, "", "  ")
	return b.String(), js
}

func setItem(ji *JSONItem, v ItemView) {
	d := v.Days
	ji.ItemID, ji.Opened, ji.DaysOpen, ji.Status = v.ID, v.Opened, &d, v.Status
}

// itemSuffix：候选行尾的事项编号、状态与已挂天数。
func itemSuffix(v ItemView) string {
	// 写明起算日：事项从最早一条痕迹算起，与条目正文里某人「等 N 天」（只算那条消息）口径不同，不写起算日会读成矛盾。
	return fmt.Sprintf(" · %s（%s，自 %s 已挂 %d 天）", v.ID, v.Status, shortDate(v.Opened), v.Days)
}

func linkList(u string) []string {
	if u == "" {
		return nil
	}
	return []string{u}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilItems(s []JSONItem) []JSONItem {
	if s == nil {
		return []JSONItem{}
	}
	return s
}

func waitingLine(c Candidate) string {
	days := "今天"
	if c.Days > 0 {
		days = fmt.Sprintf("等了 %d 天", c.Days)
	} else if c.Days < 0 {
		days = "时长不明"
	}
	s := fmt.Sprintf("- %s 等你：%s · %s · %s%s%s", whoText(c.Who, "有人"), Trunc(c.Title, 90), days, c.Where, linkSuffix(c), alsoSuffix(c))
	if c.FollowUp != "" {
		s += " · 可能已处理：" + Trunc(c.FollowUp, 50)
	}
	return s + "\n"
}

func todoLine(c Candidate) string {
	s := "- " + Trunc(c.Title, 100)
	if len(c.Who) > 0 && c.Source != SrcPR {
		s += "（" + strings.Join(c.Who, "、") + "）"
	}
	if c.Where != "" && c.Source != SrcPR {
		s += " · " + c.Where
	}
	if c.Days > 0 {
		s += fmt.Sprintf(" · %d 天前", c.Days)
	}
	s += linkSuffix(c) + alsoSuffix(c)
	if c.FollowUp != "" {
		s += " · 可能已处理：" + Trunc(c.FollowUp, 50)
	}
	return s + "\n"
}

// alsoSuffix：合并进来的其它来源，一行内列出（不另起条目）。
func alsoSuffix(c Candidate) string {
	if len(c.Also) == 0 {
		return ""
	}
	return " · 同一件事还见于：" + strings.Join(c.Also, "；")
}

func linkSuffix(c Candidate) string {
	var parts []string
	for _, l := range c.Links {
		if l.URL == "" {
			continue
		}
		u := l.URL
		if !strings.HasPrefix(u, "http") {
			u = "<" + u + ">"
		}
		parts = append(parts, "["+l.Text+"]("+u+")")
	}
	if len(parts) == 0 {
		return ""
	}
	return " · " + strings.Join(parts, " ")
}

func shortRepo(r string) string {
	if i := strings.LastIndexByte(r, '/'); i >= 0 {
		return r[i+1:]
	}
	return r
}

// WeekdayCN 是中文星期。
func WeekdayCN(t time.Time) string {
	return [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}[t.Weekday()]
}

// shortDate：YYYY-MM-DD → MM-DD；格式不对原样返回。
func shortDate(d string) string {
	if len(d) == 10 && d[4] == '-' && d[7] == '-' {
		return d[5:]
	}
	return d
}
