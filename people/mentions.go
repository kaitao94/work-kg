package people

import (
	"database/sql"
	"fmt"
	"sort"
	"unicode/utf8"

	"github.com/kaitao94/work-kg/store"
)

// MentionTerms 返回拿来在文档 / 会话正文里找人的词：姓名与中文别名（≥2 字），英文别名要 ≥5 个字符
// （太短的如 "yy"、"bx" 会在代码片段里大量误命中）。本人（me）不建，到处都是，没信息量。
func MentionTerms(f *File) map[string][]string {
	out := map[string][]string{}
	for _, p := range f.People {
		if p.ID == f.Me {
			continue
		}
		seen := map[string]bool{}
		for _, a := range append([]string{p.Name}, p.Aliases...) {
			if a == "" || seen[a] {
				continue
			}
			ascii := utf8.RuneCountInString(a) == len(a)
			if (ascii && len(a) >= 5) || (!ascii && utf8.RuneCountInString(a) >= 2) {
				seen[a] = true
				out[p.ID] = append(out[p.ID], a)
			}
		}
	}
	return out
}

// mentionKinds 是会去找人名的节点类型（代码节点不找）。
var mentionKinds = []any{"doc", "decision", "conclusion", "todo"}

// Mentions 在已入图的文档与会话决策 / 结论 / 待办里找人名，生成 节点 -MENTIONS-> person 边。
// 依赖 docs / sessions 两层已建好；人名列表变了重跑即可（来源 people-mentions 整体替换）。
func Mentions(db *sql.DB, f *File) ([]store.Edge, error) {
	terms := MentionTerms(f)
	pids := make([]string, 0, len(terms))
	for id := range terms {
		pids = append(pids, id)
	}
	sort.Strings(pids)
	var out []store.Edge
	for _, pid := range pids {
		seen := map[string]bool{}
		for _, t := range terms[pid] {
			rows, err := db.Query(`SELECT id, file, line FROM nodes WHERE kind IN (?,?,?,?) AND instr(text, ?) > 0`, append(mentionKinds, t)...)
			if err != nil {
				return nil, fmt.Errorf("mentions %s: %w", t, err)
			}
			for rows.Next() {
				var id, file string
				var line int
				if err := rows.Scan(&id, &file, &line); err != nil {
					rows.Close()
					return nil, fmt.Errorf("mentions %s scan: %w", t, err)
				}
				if seen[id] {
					continue
				}
				seen[id] = true
				ev := file
				if line > 0 {
					ev = fmt.Sprintf("%s:%d", file, line)
				}
				out = append(out, store.Edge{Src: id, Dst: PPerson + pid, Kind: "MENTIONS", Evidence: ev})
			}
			if err := rows.Close(); err != nil {
				return nil, fmt.Errorf("mentions %s close: %w", t, err)
			}
		}
	}
	return out, nil
}
