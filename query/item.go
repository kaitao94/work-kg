package query

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var reItemID = regexp.MustCompile(`^(?:item:)?it-(\d+)$`)

// itemNodeID 把事项编号归一成图节点 id：it-3 / IT-03 / item:it-3 → item:it-0003（编号按 4 位补零写入，见 today.AssignItems）。
func itemNodeID(s string) (string, bool) {
	m := reItemID.FindStringSubmatch(strings.ToLower(s))
	if m == nil {
		return "", false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("item:it-%04d", n), true
}

// maxItemDetails 是按关键词命中多件时展开详情的件数，其余只列一行。
const maxItemDetails = 5

// Item 查事项（kg today 跨天跟踪的一件事）：给编号（it-0003 / item:it-0003）直接出详情；
// 给关键词在事项标题与痕迹里找（空格分隔取交集），命中多件时前 5 件出详情、其余列一行。
// 详情 = 状态、首次出现、已挂天数、关闭原因、状态历史、全部痕迹（来源、位置 / 链接、人），以及图里连到的人与聊天 / 会话节点。
func (q Q) Item(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "要给事项编号（如 it-0003）或关键词", nil
	}
	var ids []string
	if id, ok := itemNodeID(s); ok {
		ids = []string{id}
	} else {
		where := []string{"kind = 'item'"}
		var args []any
		for _, w := range strings.Fields(s) {
			where = append(where, `(name LIKE ? ESCAPE '\' OR text LIKE ? ESCAPE '\')`)
			like := "%" + likeEscape.Replace(w) + "%"
			args = append(args, like, like)
		}
		args = append(args, maxRows)
		var err error
		ids, err = q.col(`SELECT id FROM nodes WHERE `+strings.Join(where, " AND ")+` ORDER BY id DESC LIMIT ?`, args...)
		if err != nil {
			return "", err
		}
	}
	if len(ids) == 0 {
		return fmt.Sprintf("没有事项匹配「%s」（事项由 kg today 每天写进图，来源 items）", s), nil
	}
	var b strings.Builder
	if len(ids) > 1 {
		fmt.Fprintf(&b, "命中 %d 件事项：\n", len(ids))
	}
	for i, id := range ids {
		var name, text string
		err := q.DB.QueryRow(`SELECT name, text FROM nodes WHERE id = ? AND kind = 'item'`, id).Scan(&name, &text)
		if err != nil {
			if len(ids) == 1 {
				return fmt.Sprintf("没有事项 %s", strings.TrimPrefix(id, "item:")), nil
			}
			continue
		}
		if i >= maxItemDetails {
			fmt.Fprintf(&b, "- %s\n", oneLine(name, 120))
			continue
		}
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(text)
		out, err := q.rels(id, false, "TRACKS", "MENTIONS")
		if err != nil {
			return "", err
		}
		writeRels(&b, "图里关联", out)
	}
	return b.String(), nil
}
