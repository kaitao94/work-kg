package query

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/kaitao94/work-kg/people"
)

// PeopleEdgeKinds 是协作层的边类型（ALIAS 只用于解析名字，不展示）。
var PeopleEdgeKinds = []string{"REPORTS_TO", "REACH_VIA", "ROLE_IN", "MEMBER_OF", "ON_TOOL", "OWNS", "ACCESS",
	"ENV_OF", "PART_OF", "INVOLVES", "COMMITS", "AUTHORED_PR", "REVIEWS", "IDENTITY"}

// 出边 / 入边的中文读法。
var outLabel = map[string]string{
	"REPORTS_TO": "汇报给", "REACH_VIA": "沟通渠道", "ROLE_IN": "产品线角色", "MEMBER_OF": "所在群", "ON_TOOL": "所在工具",
	"OWNS": "持有账号", "ACCESS": "可访问环境", "ENV_OF": "属于产品线", "PART_OF": "属于产品线", "INVOLVES": "涉及",
	"COMMITS": "提交代码", "AUTHORED_PR": "发起 PR", "REVIEWS": "评审 PR", "IDENTITY": "平台身份",
}
var inLabel = map[string]string{
	"REPORTS_TO": "下属", "REACH_VIA": "走这个渠道的人", "ROLE_IN": "参与的人", "MEMBER_OF": "成员", "ON_TOOL": "在这上面的群 / 账号",
	"OWNS": "持有人", "ACCESS": "能访问它的账号", "ENV_OF": "环境", "PART_OF": "代码仓", "INVOLVES": "用到它的流程",
	"COMMITS": "提交者", "AUTHORED_PR": "PR 发起人", "REVIEWS": "评审人", "IDENTITY": "平台身份",
}

// collectKinds 来自采集器，展示时标出「采集」，与 YAML 真值区分。
var collectKinds = map[string]bool{"COMMITS": true, "AUTHORED_PR": true, "REVIEWS": true, "IDENTITY": true}

// Who 按姓名 / 别名 / GitHub 登录名查人；查不到人时按角色关键词列候选。
func (q Q) Who(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return q.listPeople("")
	}
	ids, err := q.col(`SELECT DISTINCT src FROM edges WHERE kind = 'ALIAS' AND dst = ? ORDER BY src`, people.AliasKey(name))
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		ids, err = q.col(`SELECT id FROM nodes WHERE kind = 'person' AND (id = ? OR name = ?)`, people.PPerson+name, name)
		if err != nil {
			return "", err
		}
	}
	switch len(ids) {
	case 0:
		return q.listPeople(name)
	case 1:
		return q.describe(ids[0], 12)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "「%s」对应 %d 个人，请换全名或 id 再查：\n", name, len(ids))
	for _, id := range ids {
		fmt.Fprintf(&b, "- %s\n", id)
	}
	return b.String(), nil
}

// listPeople 按关键词（角色、备注、产品）过滤人；kw 为空列全部。
func (q Q) listPeople(kw string) (string, error) {
	rows, err := q.DB.Query(`SELECT id, name, text FROM nodes WHERE kind = 'person' AND (? = '' OR text LIKE ? ESCAPE '\' OR name LIKE ? ESCAPE '\') ORDER BY id`,
		kw, "%"+likeEscape.Replace(kw)+"%", "%"+likeEscape.Replace(kw)+"%")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	n := 0
	for rows.Next() {
		var id, nm, text string
		if err := rows.Scan(&id, &nm, &text); err != nil {
			return "", err
		}
		n++
		fmt.Fprintf(&b, "- %s %s  %s\n", nm, id, oneLine(text, 120))
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if n == 0 {
		if kw == "" {
			return "图里还没有人物。先写 ~/.config/work-kg/people.yaml 再跑 kg people。", nil
		}
		return fmt.Sprintf("没有名字、别名或角色含「%s」的人。可用 kg_who 不带参数列全部。", kw), nil
	}
	head := fmt.Sprintf("共 %d 人", n)
	if kw != "" {
		head = fmt.Sprintf("名字不是「%s」，按角色 / 备注含它找到 %d 人", kw, n)
	}
	return head + "：\n" + b.String(), nil
}

// Howto 查一件事怎么办，或一个工具 / 账号 / 环境 / 产品 / 群 / 仓的用法与关系；不带参数列目录。
func (q Q) Howto(text string) (string, error) {
	kinds := []any{"howto", "tool", "account", "env", "product", "channel", "repo"}
	text = strings.TrimSpace(text)
	if text == "" {
		rows, err := q.DB.Query(`SELECT kind, id, name FROM nodes WHERE kind IN (?,?,?,?,?,?,?) ORDER BY kind, id`, kinds...)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		var b strings.Builder
		last := ""
		for rows.Next() {
			var k, id, nm string
			if err := rows.Scan(&k, &id, &nm); err != nil {
				return "", err
			}
			if k != last {
				fmt.Fprintf(&b, "[%s]\n", k)
				last = k
			}
			fmt.Fprintf(&b, "  - %s  %s\n", nm, id)
		}
		if b.Len() == 0 {
			return "图里还没有流程 / 工具。先写 ~/.config/work-kg/people.yaml 再跑 kg people。", rows.Err()
		}
		return b.String(), rows.Err()
	}
	// 每个词都要命中名字、id 或正文之一（多词取交集）
	cond, args := "", append([]any{}, kinds...)
	for _, w := range strings.Fields(text) {
		like := "%" + likeEscape.Replace(w) + "%"
		cond += ` AND (name LIKE ? ESCAPE '\' OR id LIKE ? ESCAPE '\' OR text LIKE ? ESCAPE '\')`
		args = append(args, like, like, like)
	}
	ids, err := q.col(`SELECT id FROM nodes WHERE kind IN (?,?,?,?,?,?,?)`+cond+
		` ORDER BY CASE kind WHEN 'howto' THEN 0 ELSE 1 END, CASE WHEN name LIKE ? THEN 0 ELSE 1 END, id LIMIT 6`,
		append(args, "%"+text+"%")...)
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return fmt.Sprintf("没有流程 / 工具 / 账号 / 环境匹配「%s」。可用 kg_howto 不带参数看目录，或 kg_search 搜留档。", text), nil
	}
	var b strings.Builder
	for i, id := range ids {
		if i > 0 {
			b.WriteString("\n")
		}
		s, err := q.describe(id, 5)
		if err != nil {
			return "", err
		}
		b.WriteString(s)
	}
	return b.String(), nil
}

// describe 打印协作层节点：正文、YAML 关系、采集关系，以及提到它的会话 / 文档（最多 mentionLimit 条）。
func (q Q) describe(id string, mentionLimit int) (string, error) {
	var kind, nm, file, text string
	err := q.DB.QueryRow(`SELECT kind, name, file, text FROM nodes WHERE id = ?`, id).Scan(&kind, &nm, &file, &text)
	if err == sql.ErrNoRows {
		return id + " 只作为边终点存在（YAML 里没定义）。\n", nil
	}
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s [%s] %s\n", nm, kind, id)
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			fmt.Fprintf(&b, "  %s\n", line)
		}
	}
	out, err := q.rels(id, false, PeopleEdgeKinds...)
	if err != nil {
		return "", err
	}
	in, err := q.rels(id, true, PeopleEdgeKinds...)
	if err != nil {
		return "", err
	}
	names, err := q.names(append(out, in...))
	if err != nil {
		return "", err
	}
	writeGrouped(&b, out, outLabel, names)
	writeGrouped(&b, in, inLabel, names)

	var total int
	// JOIN nodes：重建文档 / 会话后残留的悬空边不计数，与下面列出的条目口径一致
	if err := q.DB.QueryRow(`SELECT COUNT(*) FROM edges e JOIN nodes n ON n.id = e.src WHERE e.dst = ? AND e.kind = 'MENTIONS'`, id).Scan(&total); err != nil {
		return "", err
	}
	if total > 0 && mentionLimit > 0 {
		// 最近 4 条聊天条目（id 含日期，倒序即最新）排最前：会话决策多的人，聊天条目否则永远挤不进前 N 条
		rows, err := q.DB.Query(`SELECT kind, file, line, text FROM (
				SELECT n.id, n.kind, n.file, n.line, n.text,
					ROW_NUMBER() OVER (PARTITION BY n.kind = 'chatitem' ORDER BY n.id DESC) AS rn
				FROM edges e JOIN nodes n ON n.id = e.src
				WHERE e.dst = ? AND e.kind = 'MENTIONS')
			ORDER BY CASE WHEN kind = 'chatitem' AND rn <= 4 THEN 0 WHEN kind = 'decision' THEN 1 WHEN kind = 'todo' THEN 2
				WHEN kind = 'conclusion' THEN 3 WHEN kind = 'chatitem' THEN 4 ELSE 5 END, id DESC LIMIT ?`, id, mentionLimit)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		fmt.Fprintf(&b, "  提到的会话 / 聊天 / 文档（共 %d，列 %d；全部用 kg_docs_for %s）：\n", total, min(total, mentionLimit), id)
		for rows.Next() {
			var k, f, t string
			var line int
			if err := rows.Scan(&k, &f, &line, &t); err != nil {
				return "", err
			}
			if k == "doc" {
				fmt.Fprintf(&b, "    - [doc] %s\n", f)
			} else {
				fmt.Fprintf(&b, "    - [%s] %s  (%s)\n", k, oneLine(t, 120), loc(f, line))
			}
		}
		if err := rows.Err(); err != nil {
			return "", err
		}
	}
	return b.String(), nil
}

// names 批量取对端节点的显示名。
func (q Q) names(rs []Rel) (map[string]string, error) {
	out := map[string]string{}
	for _, r := range rs {
		if _, ok := out[r.Other]; ok {
			continue
		}
		var nm string
		err := q.DB.QueryRow(`SELECT name FROM nodes WHERE id = ?`, r.Other).Scan(&nm)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		out[r.Other] = nm
	}
	return out, nil
}

// writeGrouped 按边类型分组输出；采集来的边按次数从多到少排，并标「采集」。
func writeGrouped(b *strings.Builder, rs []Rel, labels map[string]string, names map[string]string) {
	groups := map[string][]Rel{}
	var order []string
	for _, r := range rs {
		if _, ok := groups[r.Kind]; !ok {
			order = append(order, r.Kind)
		}
		groups[r.Kind] = append(groups[r.Kind], r)
	}
	for _, k := range order {
		g := groups[k]
		if collectKinds[k] {
			sort.SliceStable(g, func(i, j int) bool { return leadingInt(g[i].Evidence) > leadingInt(g[j].Evidence) })
		}
		tag := ""
		if collectKinds[k] {
			tag = "（采集）"
		}
		fmt.Fprintf(b, "  %s%s：\n", labels[k], tag)
		for i, r := range g {
			if i >= 15 {
				fmt.Fprintf(b, "    … 另有 %d 条\n", len(g)-15)
				break
			}
			disp := r.Other
			if n := names[r.Other]; n != "" && n != strings.TrimPrefix(r.Other, people.PRepo) {
				disp = n + " (" + r.Other + ")"
			}
			ev := ""
			if r.Evidence != "" && r.Evidence != "people.yaml" {
				ev = "  — " + r.Evidence
			}
			fmt.Fprintf(b, "    - %s%s\n", disp, ev)
		}
	}
}

// leadingInt 取证据里第一个整数（如「评审 12 个 PR」→ 12），用于排序。
func leadingInt(s string) int {
	n, found := 0, false
	for _, r := range s {
		if r >= '0' && r <= '9' {
			n = n*10 + int(r-'0')
			found = true
		} else if found {
			break
		}
	}
	return n
}
