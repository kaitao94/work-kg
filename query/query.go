// Package query 是图谱的只读查询层，供 MCP 服务与命令行共用。
// 所有函数返回给人 / 给模型读的纯文本，结果条数有上限，避免一次吐爆上下文。
package query

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
)

// Q 包一个只读数据库连接。
type Q struct{ DB *sql.DB }

const maxRows = 60

// splitTerms 拆词：FTS5 trigram 按「字符」切三元组，<3 个字符的词（如中文「纯」）索引查不到，单独走 LIKE。
func splitTerms(s string) (long, short []string) {
	for _, w := range strings.Fields(s) {
		if len([]rune(w)) >= 3 {
			long = append(long, `"`+strings.ReplaceAll(w, `"`, `""`)+`"`)
		} else {
			short = append(short, w)
		}
	}
	return long, short
}

// Search 全文检索节点名与正文（多词取交集）；kind 为空不限，repo 按前缀匹配（如 sess: 只查会话）。
func (q Q) Search(text, kind, repo string, limit int) (string, error) {
	if limit <= 0 || limit > maxRows {
		limit = 20
	}
	long, short := splitTerms(text)
	if len(long) == 0 && len(short) == 0 {
		return "query 为空。", nil
	}
	shortCond, args := "", []any{}
	for _, w := range short {
		shortCond += ` AND (n.name LIKE ? ESCAPE '\' OR n.text LIKE ? ESCAPE '\' OR n.id LIKE ? ESCAPE '\')`
		like := "%" + likeEscape.Replace(w) + "%"
		args = append(args, like, like, like)
	}
	var rows *sql.Rows
	var err error
	if len(long) > 0 {
		all := append([]any{strings.Join(long, " AND ")}, args...)
		rows, err = q.DB.Query(`SELECT n.id, n.kind, n.repo, n.file, n.line, snippet(nodes_fts, 2, '«', '»', '…', 16)
			FROM nodes_fts f JOIN nodes n ON n.id = f.id
			WHERE nodes_fts MATCH ?`+shortCond+` AND (? = '' OR n.kind = ?) AND n.repo LIKE ? || '%'
			ORDER BY bm25(nodes_fts) LIMIT ?`, append(all, kind, kind, repo, limit)...)
	} else {
		all := append([]any{short[0]}, args...)
		rows, err = q.DB.Query(`SELECT n.id, n.kind, n.repo, n.file, n.line, substr(n.text, max(1, instr(n.text, ?) - 40), 160)
			FROM nodes n WHERE 1 = 1`+shortCond+` AND (? = '' OR n.kind = ?) AND n.repo LIKE ? || '%' LIMIT ?`,
			append(all, kind, kind, repo, limit)...)
	}
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	n := 0
	for rows.Next() {
		var id, k, r, file, snip string
		var line int
		if err := rows.Scan(&id, &k, &r, &file, &line, &snip); err != nil {
			return "", err
		}
		n++
		fmt.Fprintf(&b, "- [%s] %s  (%s %s)\n  %s\n", k, id, r, loc(file, line), oneLine(snip, 200))
	}
	if n == 0 {
		return fmt.Sprintf("没有命中「%s」（多词取交集）。可减少词数、换同义词，或只搜表名 / 路径片段。", text), rows.Err()
	}
	return b.String(), rows.Err()
}

// Resolve 把用户给的名字解析成节点 ID：精确 ID → 路由 / 表名 → 以 .名字 结尾的 Go 符号 → 只作为边终点存在的接口方法。
func (q Q) Resolve(name string) ([]string, error) {
	name = strings.TrimSpace(name)
	try := []struct {
		sql  string
		args []any
	}{
		{`SELECT id FROM nodes WHERE id = ?`, []any{name}},
		{`SELECT id FROM nodes WHERE kind IN ('route','table') AND name = ?`, []any{name}},
		// Go 符号区分大小写（reminderHandler.create ≠ ReminderHandler.Create），不能用 SQLite 默认不分大小写的 LIKE
		{`SELECT id FROM nodes WHERE kind IN ('func','method','struct','interface') AND (substr(id, -length(?)) = ? OR substr(id, -length(?)) = ?)`, []any{"." + name, "." + name, "/" + name, "/" + name}},
		{`SELECT DISTINCT dst FROM edges WHERE kind IN ('CALLS','IMPLEMENTS') AND substr(dst, -length(?)) = ?`, []any{"." + name, "." + name}},
	}
	for _, t := range try {
		ids, err := q.col(t.sql, t.args...)
		if err != nil || len(ids) > 0 {
			return ids, err
		}
	}
	return nil, nil
}

func (q Q) col(query string, args ...any) ([]string, error) {
	rows, err := q.DB.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// resolveOne 解析出唯一节点；0 个或多个时返回给调用方的提示文本。
func (q Q) resolveOne(name string) (string, string, error) {
	ids, err := q.Resolve(name)
	if err != nil {
		return "", "", err
	}
	switch {
	case len(ids) == 0:
		return "", fmt.Sprintf("找不到「%s」。可先用 kg_search 搜，再把结果里的完整 ID 传进来。", name), nil
	case len(ids) > 1:
		sort.Strings(ids)
		if len(ids) > 20 {
			ids = ids[:20]
		}
		return "", fmt.Sprintf("「%s」有 %d+ 个候选，请用完整 ID 再查：\n- %s", name, len(ids), strings.Join(ids, "\n- ")), nil
	}
	return ids[0], "", nil
}

// Rel 是一条带对端节点信息的边。
type Rel struct {
	Kind, Other, OtherKind, Evidence string
}

func (q Q) rels(id string, incoming bool, kinds ...string) ([]Rel, error) {
	self, other := "src", "dst"
	if incoming {
		self, other = "dst", "src"
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(kinds)), ",")
	args := []any{id}
	for _, k := range kinds {
		args = append(args, k)
	}
	rows, err := q.DB.Query(fmt.Sprintf(`SELECT e.kind, e.%s, COALESCE(n.kind, ''), e.evidence FROM edges e
		LEFT JOIN nodes n ON n.id = e.%s WHERE e.%s = ? AND e.kind IN (%s) ORDER BY e.kind, e.%s`, other, other, self, ph, other), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rel
	for rows.Next() {
		var r Rel
		if err := rows.Scan(&r.Kind, &r.Other, &r.OtherKind, &r.Evidence); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func writeRels(b *strings.Builder, title string, rs []Rel) {
	if len(rs) == 0 {
		return
	}
	fmt.Fprintf(b, "%s（%d）：\n", title, len(rs))
	for i, r := range rs {
		if i >= maxRows {
			fmt.Fprintf(b, "  … 另有 %d 条\n", len(rs)-maxRows)
			break
		}
		fmt.Fprintf(b, "  - %s %s  [%s]\n", r.Kind, r.Other, r.Evidence)
	}
}

// Node 打印节点详情与全部直接关系。
func (q Q) Node(name string) (string, error) {
	id, msg, err := q.resolveOne(name)
	if id == "" {
		return msg, err
	}
	var b strings.Builder
	var kind, repo, file, text string
	var line int
	err = q.DB.QueryRow(`SELECT kind, repo, file, line, text FROM nodes WHERE id = ?`, id).Scan(&kind, &repo, &file, &line, &text)
	if err == sql.ErrNoRows {
		fmt.Fprintf(&b, "%s（只作为边终点存在，多为接口方法）\n", id)
	} else if err != nil {
		return "", err
	} else {
		fmt.Fprintf(&b, "%s [%s] %s %s\n%s\n", id, kind, repo, loc(file, line), oneLine(text, 600))
	}
	all := append([]string{"CALLS", "HANDLES", "CROSS_HTTP", "HTTP_CALL", "IMPLEMENTS", "USES_TABLE", "MENTIONS", "DECIDED_IN"}, PeopleEdgeKinds...)
	out, err := q.rels(id, false, all...)
	if err != nil {
		return "", err
	}
	in, err := q.rels(id, true, all...)
	if err != nil {
		return "", err
	}
	writeRels(&b, "出边", out)
	writeRels(&b, "入边", in)
	return b.String(), nil
}

// Callers 列出直接调用方（含经接口调用、HTTP 跨服务调用、路由入口）。
func (q Q) Callers(name string) (string, error) {
	id, msg, err := q.resolveOne(name)
	if id == "" {
		return msg, err
	}
	var b strings.Builder
	direct, err := q.rels(id, true, "CALLS", "HANDLES", "CROSS_HTTP")
	if err != nil {
		return "", err
	}
	writeRels(&b, "直接调用方 "+id, direct)
	ifaces, err := q.rels(id, false, "IMPLEMENTS")
	if err != nil {
		return "", err
	}
	for _, iface := range ifaces {
		via, err := q.rels(iface.Other, true, "CALLS")
		if err != nil {
			return "", err
		}
		writeRels(&b, "经接口 "+iface.Other+" 调用", via)
	}
	if b.Len() == 0 {
		return id + " 在图里没有调用方（可能是入口、死代码，或经反射 / 函数值调用，静态分析看不到）。", nil
	}
	return b.String(), nil
}

// Callees 列出它调用的函数、访问的表、发起的 HTTP 调用。
func (q Q) Callees(name string) (string, error) {
	id, msg, err := q.resolveOne(name)
	if id == "" {
		return msg, err
	}
	rs, err := q.rels(id, false, "CALLS", "USES_TABLE", "HTTP_CALL", "CROSS_HTTP", "HANDLES")
	if err != nil {
		return "", err
	}
	if len(rs) == 0 {
		return id + " 没有出边。", nil
	}
	var b strings.Builder
	writeRels(&b, id+" 调用 / 访问", rs)
	return b.String(), nil
}

// Route 按路径片段查路由、处理函数与跨服务调用方。
func (q Q) Route(path string) (string, error) {
	ids, err := q.col(`SELECT id FROM nodes WHERE kind = 'route' AND name LIKE ? ORDER BY id LIMIT 30`, "%"+path+"%")
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return fmt.Sprintf("没有路径含「%s」的路由。", path), nil
	}
	var b strings.Builder
	for _, id := range ids {
		var file string
		var line int
		_ = q.DB.QueryRow(`SELECT file, line FROM nodes WHERE id = ?`, id).Scan(&file, &line)
		fmt.Fprintf(&b, "%s  (注册于 %s)\n", id, loc(file, line))
		hs, err := q.rels(id, false, "HANDLES")
		if err != nil {
			return "", err
		}
		for _, h := range hs {
			fmt.Fprintf(&b, "  处理函数: %s\n", h.Other)
		}
		cs, err := q.rels(id, true, "CROSS_HTTP")
		if err != nil {
			return "", err
		}
		for _, c := range cs {
			fmt.Fprintf(&b, "  跨服务调用方: %s  [%s]\n", c.Other, c.Evidence)
		}
	}
	return b.String(), nil
}

// Table 列出读写某表的函数（按仓分组）、提到它的文档与会话决策。
func (q Q) Table(name string) (string, error) {
	id := "table:" + strings.ToLower(strings.TrimSpace(name))
	rows, err := q.DB.Query(`SELECT e.repo, e.src, e.evidence FROM edges e WHERE e.dst = ? AND e.kind = 'USES_TABLE' ORDER BY e.repo, e.src`, id)
	if err != nil {
		return "", err
	}
	byRepo := map[string][]string{}
	var repos []string
	for rows.Next() {
		var repo, src, ev string
		if err := rows.Scan(&repo, &src, &ev); err != nil {
			rows.Close()
			return "", err
		}
		if _, ok := byRepo[repo]; !ok {
			repos = append(repos, repo)
		}
		byRepo[repo] = append(byRepo[repo], src+"  ["+ev+"]")
	}
	rows.Close()
	var b strings.Builder
	if len(repos) == 0 {
		fmt.Fprintf(&b, "代码里没找到访问 %s 的函数。\n", id)
	}
	for _, r := range repos {
		fmt.Fprintf(&b, "%s（%d 个函数）：\n", r, len(byRepo[r]))
		for i, s := range byRepo[r] {
			if i >= 25 {
				fmt.Fprintf(&b, "  … 另有 %d 个\n", len(byRepo[r])-25)
				break
			}
			fmt.Fprintf(&b, "  - %s\n", s)
		}
	}
	more, err := q.DocsFor(id)
	if err != nil {
		return "", err
	}
	b.WriteString(more)
	return b.String(), nil
}

// DocsFor 列出提到该节点的文档与会话决策 / 结论 / 待办。
func (q Q) DocsFor(name string) (string, error) {
	id, msg, err := q.resolveOne(name)
	if id == "" {
		return msg, err
	}
	var total int
	if err := q.DB.QueryRow(`SELECT COUNT(*) FROM edges WHERE dst = ? AND kind = 'MENTIONS'`, id).Scan(&total); err != nil {
		return "", err
	}
	rows, err := q.DB.Query(`SELECT n.kind, n.id, n.file, n.line, n.text FROM edges e JOIN nodes n ON n.id = e.src
		WHERE e.dst = ? AND e.kind = 'MENTIONS'
		ORDER BY CASE n.kind WHEN 'doc' THEN 1 ELSE 0 END, n.id LIMIT ?`, id, maxRows)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	n := 0
	for rows.Next() {
		var kind, nid, file, text string
		var line int
		if err := rows.Scan(&kind, &nid, &file, &line, &text); err != nil {
			return "", err
		}
		if n == 0 {
			fmt.Fprintf(&b, "提到 %s 的文档 / 会话：\n", id)
		}
		n++
		if kind == "doc" {
			fmt.Fprintf(&b, "  - [doc] %s\n", file)
		} else {
			fmt.Fprintf(&b, "  - [%s] %s  (%s)\n", kind, oneLine(text, 160), loc(file, line))
		}
	}
	if total > n {
		fmt.Fprintf(&b, "  … 共 %d 条，只列前 %d\n", total, n)
	}
	return b.String(), rows.Err()
}

// Impact 反向追溯改动某符号会波及谁：调用方（含经接口）→ 路由 → 跨服务调用方，按层列出。
func (q Q) Impact(name string, depth int) (string, error) {
	id, msg, err := q.resolveOne(name)
	if id == "" {
		return msg, err
	}
	if depth <= 0 || depth > 6 {
		depth = 3
	}
	seen := map[string]bool{id: true}
	frontier := []string{id}
	var b strings.Builder
	var routes []string
	total := 0
	for d := 1; d <= depth && len(frontier) > 0; d++ {
		var next []string
		for _, cur := range frontier {
			targets := []string{cur}
			ifs, err := q.rels(cur, false, "IMPLEMENTS")
			if err != nil {
				return "", err
			}
			for _, i := range ifs {
				targets = append(targets, i.Other)
			}
			for _, t := range targets {
				rs, err := q.rels(t, true, "CALLS", "HANDLES", "CROSS_HTTP")
				if err != nil {
					return "", err
				}
				for _, r := range rs {
					if seen[r.Other] {
						continue
					}
					seen[r.Other] = true
					next = append(next, r.Other)
					if strings.HasPrefix(r.Other, "route:") {
						routes = append(routes, r.Other)
					}
				}
			}
		}
		sort.Strings(next)
		total += len(next)
		if len(next) > 0 {
			fmt.Fprintf(&b, "第 %d 层（%d）：\n", d, len(next))
			for i, n := range next {
				if i >= 40 {
					fmt.Fprintf(&b, "  … 另有 %d 个\n", len(next)-40)
					break
				}
				fmt.Fprintf(&b, "  - %s\n", n)
			}
		}
		frontier = next
	}
	sort.Strings(routes)
	head := fmt.Sprintf("改 %s 在 %d 层内波及 %d 个节点，其中对外路由 %d 个", id, depth, total, len(routes))
	if len(routes) > 0 {
		head += "：\n  " + strings.Join(routes, "\n  ")
	}
	return head + "\n\n" + b.String(), nil
}

var likeEscape = strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)

func loc(file string, line int) string {
	if line > 0 {
		return fmt.Sprintf("%s:%d", file, line)
	}
	return file
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}
