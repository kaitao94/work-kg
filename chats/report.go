package chats

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

// Topic 是 dev-notes 下的一个业务话题目录；Link 相对日报所在目录。
type Topic struct {
	Name string
	Link string
}

// LoadTopics 列 topicsDir 下的话题目录（跳过 _ 开头的模板 / 参考目录与日报自己的目录），
// 链接优先指向台账.md，其次 README.md，都没有就指目录。
func LoadTopics(topicsDir, reportDir string) ([]Topic, error) {
	entries, err := os.ReadDir(topicsDir)
	if err != nil {
		return nil, fmt.Errorf("读话题目录 %s: %w", topicsDir, err)
	}
	selfAbs, _ := filepath.Abs(reportDir)
	var out []Topic
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") || utf8.RuneCountInString(name) < 2 {
			continue
		}
		dir := filepath.Join(topicsDir, name)
		if abs, _ := filepath.Abs(dir); abs == selfAbs {
			continue
		}
		target := dir
		for _, f := range []string{"台账.md", "README.md"} {
			if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
				target = filepath.Join(dir, f)
				break
			}
		}
		rel, err := filepath.Rel(reportDir, target)
		if err != nil {
			rel = target
		}
		out = append(out, Topic{Name: name, Link: rel})
	}
	return out, nil
}

// MatchTopics 返回正文里出现的话题名（长名优先；被更长命中包含的短名丢掉，如命中「推送payload」就不再报「推送」），最多 2 个。
func MatchTopics(text string, topics []Topic) []Topic {
	ts := append([]Topic{}, topics...)
	sort.SliceStable(ts, func(i, j int) bool {
		return utf8.RuneCountInString(ts[i].Name) > utf8.RuneCountInString(ts[j].Name)
	})
	low := strings.ToLower(text)
	var hit []Topic
	for _, t := range ts {
		n := strings.ToLower(t.Name)
		if !strings.Contains(low, n) {
			continue
		}
		covered := false
		for _, h := range hit {
			if strings.Contains(strings.ToLower(h.Name), n) {
				covered = true
				break
			}
		}
		if !covered {
			hit = append(hit, t)
		}
		if len(hit) == 2 {
			break
		}
	}
	return hit
}

// WorkLine 拼日报的「关联工作」：PR 状态 + 话题链接；都没有就标未关联。
func WorkLine(prs []PRStatus, topics []Topic) string {
	var parts, unknown []string
	for _, p := range prs {
		switch {
		case p.Repo == "":
			unknown = append(unknown, fmt.Sprintf("#%d", p.Num))
		case p.Err != "":
			parts = append(parts, fmt.Sprintf("[%s#%d](https://github.com/%s/pull/%d) 查询失败", p.Repo, p.Num, p.Repo, p.Num))
		default:
			parts = append(parts, fmt.Sprintf("[%s#%d](https://github.com/%s/pull/%d) %s「%s」", p.Repo, p.Num, p.Repo, p.Num, p.State, p.Title))
		}
	}
	for _, t := range topics {
		parts = append(parts, fmt.Sprintf("话题 [%s](%s)", t.Name, t.Link))
	}
	if len(parts) == 0 {
		s := "未关联到在途工作"
		if len(unknown) > 0 {
			s += "（" + strings.Join(unknown, "、") + " 定位不到仓，未查）"
		}
		return s
	}
	if len(unknown) > 0 {
		parts = append(parts, strings.Join(unknown, "、")+" 定位不到仓")
	}
	return strings.Join(parts, "；")
}

// DayReport 是一天日报的全部输入。
type DayReport struct {
	Date        string
	FeishuConvs int
	FeishuMsgs  int
	InboxFiles  int
	Entries     []Entry
	Images      []string // 待人工转文字的截图
	Notes       []string // 截断、跳过、失败等运行备注
}

// RenderReport 渲染日报：①等我回复 / 我的待办 ②决策与结论 ③未决问题 ④别人的待办 ⑤运行备注。每条一行。
func RenderReport(r DayReport) string {
	var mine, decided, open, others []*Entry
	for i := range r.Entries {
		e := &r.Entries[i]
		switch {
		case e.Mine:
			mine = append(mine, e)
		case e.Kind == "decision" || e.Kind == "conclusion":
			decided = append(decided, e)
		case e.Kind == "question":
			open = append(open, e)
		default:
			others = append(others, e)
		}
	}
	// 等我回复排在我的待办前面
	sort.SliceStable(mine, func(i, j int) bool { return mine[i].Kind == "waiting" && mine[j].Kind != "waiting" })
	var b strings.Builder
	fmt.Fprintf(&b, "# 每日聊天 %s\n\n", r.Date)
	fmt.Fprintf(&b, "- 来源：飞书 %d 个会话（%d 条消息）、收件箱 %d 个文件；抽出 %d 条\n", r.FeishuConvs, r.FeishuMsgs, r.InboxFiles, len(r.Entries))
	b.WriteString("- 由 `kg chats` 生成，只含抽取条目，不含聊天原文；条目已入知识图谱（kg_search 可搜）\n")
	section := func(title string, es []*Entry) {
		fmt.Fprintf(&b, "\n## %s\n\n", title)
		if len(es) == 0 {
			b.WriteString("- 无\n")
			return
		}
		for _, e := range es {
			b.WriteString(reportLine(e))
		}
	}
	section("等我回复 / 我的待办", mine)
	section("决策与结论", decided)
	section("未决问题", open)
	section("别人的待办", others)
	if len(r.Images) > 0 || len(r.Notes) > 0 {
		b.WriteString("\n## 运行备注\n\n")
		for _, img := range r.Images {
			fmt.Fprintf(&b, "- 待人工转文字：[%s](%s)\n", filepath.Base(img), mdPath(img))
		}
		for _, n := range r.Notes {
			fmt.Fprintf(&b, "- %s\n", n)
		}
	}
	return b.String()
}

// mdPath 把本地路径写成 Markdown 链接目标：用 <…> 包起来，路径里的空格、括号不会把链接截断。
func mdPath(p string) string { return "<" + p + ">" }

func reportLine(e *Entry) string {
	content := e.Text
	switch {
	case e.Kind == "waiting":
		content = "等我：" + content
	case e.Kind == "todo" && e.Owner != "" && !e.Mine:
		content += "（谁做：" + e.Owner + "）"
	case e.Kind == "conclusion":
		content = "结论：" + content
	}
	ppl := "—"
	if len(e.Others) > 0 {
		ppl = strings.Join(e.Others, "、")
	}
	link := "无原消息链接"
	switch {
	case strings.HasPrefix(e.Link, "http"):
		link = "[原消息](" + e.Link + ")"
	case e.Link != "":
		link = "[原文](" + mdPath(e.Link) + ")"
	}
	work := e.Work
	if work == "" {
		work = "未关联到在途工作"
	}
	return fmt.Sprintf("- %s · %s · %s · %s · %s\n", content, convLabel(e.Conv), ppl, link, work)
}

// convLabel 是日报里的会话名：单聊的会话名就是对方姓名，加前缀免得和「相关人」看成一回事。
func convLabel(c *Conv) string {
	if c.Kind == "飞书单聊" {
		return "单聊·" + c.Name
	}
	return c.Name
}
