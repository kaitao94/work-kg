// Package docs 把仓外散落的文档（留档、记忆、下载的文件）读成文本入图，
// 并按字典（路由路径、表名、Type.Method）给文档连 MENTIONS 边到代码节点。
package docs

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kaitao94/work-kg/store"
)

// Source 是一个文档来源目录。
type Source struct {
	Name     string   `json:"name"`      // 来源名，写入节点 repo 字段（如 dev-notes）
	Dir      string   `json:"dir"`       // 根目录
	MaxDepth int      `json:"max_depth"` // 0 = 不限
	Exclude  []string `json:"exclude"`   // 目录名（任意层）或相对路径前缀
	Exts     []string `json:"exts"`      // 为空用默认
}

var defaultExts = []string{".md", ".txt", ".sql", ".pdf", ".docx", ".doc", ".rtf", ".xlsx"}

const (
	maxFileBytes = 30 << 20  // 超过 30MB 的文件跳过
	maxTextBytes = 400 << 10 // 入库正文上限 400KB
)

// Doc 是读出来的一份文档。
type Doc struct {
	Rel  string
	Text string
}

// Collect 遍历来源目录，返回文档与跳过原因（转换失败等）。
// toTextPy 是 tools/totext.py 的绝对路径。
func Collect(src Source, toTextPy string) ([]Doc, []string) {
	exts := src.Exts
	if len(exts) == 0 {
		exts = defaultExts
	}
	var docs []Doc
	var skipped []string
	root := filepath.Clean(src.Dir)
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("%s: %v", p, err)) // 无权限等，记下来而不是悄悄漏掉
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		if d.IsDir() {
			if p == root {
				return nil
			}
			if excluded(d.Name(), rel, src.Exclude) {
				return filepath.SkipDir
			}
			if src.MaxDepth > 0 && strings.Count(rel, string(filepath.Separator))+1 >= src.MaxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		if !contains(exts, ext) || strings.HasPrefix(d.Name(), "~$") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("%s: %v", rel, err))
			return nil
		}
		if info.Size() > maxFileBytes || info.Size() == 0 {
			return nil
		}
		text, err := toText(p, ext, toTextPy)
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("%s: %v", rel, err))
			return nil
		}
		text = truncateUTF8(text, maxTextBytes)
		docs = append(docs, Doc{Rel: rel, Text: text})
		return nil
	})
	return docs, skipped
}

func excluded(name, rel string, ex []string) bool {
	if strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" {
		return true
	}
	for _, e := range ex {
		if name == e || rel == e || strings.HasPrefix(rel, e+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// truncateUTF8 截到不超过 n 字节，且不切断多字节字符（中文按字节截会留半个字）。
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func toText(p, ext, toTextPy string) (string, error) {
	switch ext {
	case ".md", ".txt", ".sql":
		b, err := os.ReadFile(p)
		return string(b), err
	case ".docx", ".doc", ".rtf":
		return run("textutil", "-convert", "txt", "-stdout", p)
	case ".pdf", ".xlsx":
		// -P：不把脚本目录 / 当前目录放进 sys.path（文件来自下载目录，按不可信处理）；
		// -E：忽略 PYTHON* 环境变量。不用 -I，因为 -I 会连用户 site-packages（pypdf/openpyxl 装在那）一起关掉。
		return run("python3", "-P", "-E", toTextPy, p)
	}
	return "", fmt.Errorf("unsupported ext %s", ext)
}

func run(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if i := strings.LastIndex(msg, "\n"); i >= 0 {
			msg = msg[i+1:]
		}
		return "", fmt.Errorf("%s: %w %s", name, err, msg)
	}
	return out.String(), nil
}

// Dict 是从图里已有代码节点构造的匹配字典。
type Dict struct {
	tables  map[string]string   // 表名 -> 节点 ID
	methods map[string][]string // "Recv.Method" -> 节点 ID（可能多个包同名）
	routes  map[string][]string // 路由路径或其 ≥2 段的后缀 -> 路由节点 ID
}

// LoadDict 从数据库读出路由、表、方法节点，构造字典。
func LoadDict(st *store.Store) (*Dict, error) {
	d := &Dict{tables: map[string]string{}, methods: map[string][]string{}, routes: map[string][]string{}}
	rows, err := st.DB.Query(`SELECT id, kind, name FROM nodes WHERE kind IN ('table','method','route')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, kind, name string
		if err := rows.Scan(&id, &kind, &name); err != nil {
			return nil, err
		}
		switch kind {
		case "table":
			// 只收带下划线且够长的表名，避免 users / ticket 这类常用词误连
			if strings.Contains(name, "_") && len(name) >= 8 {
				d.tables[name] = id
			}
		case "method":
			// id 形如 go:<pkg>.<Recv>.<Method>，取最后两段
			parts := strings.Split(id, ".")
			if len(parts) >= 2 {
				key := parts[len(parts)-2] + "." + parts[len(parts)-1]
				d.methods[key] = append(d.methods[key], id)
			}
		case "route":
			segs := strings.Split(strings.Trim(name, "/"), "/")
			for i := 0; i+2 <= len(segs); i++ {
				suffix := "/" + strings.Join(segs[i:], "/")
				d.routes[suffix] = appendUniq(d.routes[suffix], id)
			}
		}
	}
	return d, rows.Err()
}

func appendUniq(xs []string, x string) []string {
	for _, v := range xs {
		if v == x {
			return xs
		}
	}
	return append(xs, x)
}

var (
	wordRe  = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	methRe  = regexp.MustCompile(`\b([A-Z][A-Za-z0-9_]*)\.([A-Za-z][A-Za-z0-9_]*)\b`)
	routeRe = regexp.MustCompile(`/?[A-Za-z][A-Za-z0-9_\-]*(?:/[A-Za-z0-9_\-{}:]+)+`)
)

// maxRouteFanout：一个后缀命中超过这么多路由（如 /list）就不连，太含糊。
const maxRouteFanout = 3

// Mentions 返回文档文本里提到的代码节点 ID（去重）。
func (d *Dict) Mentions(text string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, w := range wordRe.FindAllString(text, -1) {
		if id, ok := d.tables[strings.ToLower(w)]; ok {
			add(id)
		}
	}
	for _, m := range methRe.FindAllStringSubmatch(text, -1) {
		ids := d.methods[m[1]+"."+m[2]]
		if len(ids) > 0 && len(ids) <= maxRouteFanout {
			for _, id := range ids {
				add(id)
			}
		}
	}
	for _, r := range routeRe.FindAllString(text, -1) {
		key := "/" + strings.Trim(r, "/")
		ids := d.routes[key]
		if len(ids) > 0 && len(ids) <= maxRouteFanout {
			for _, id := range ids {
				add(id)
			}
		}
	}
	return out
}

// Build 把一个来源的文档转成节点与 MENTIONS 边。
func Build(src Source, docs []Doc, dict *Dict) ([]store.Node, []store.Edge) {
	var nodes []store.Node
	var edges []store.Edge
	for _, doc := range docs {
		id := "doc:" + src.Name + "/" + doc.Rel
		nodes = append(nodes, store.Node{
			ID: id, Kind: "doc", Name: filepath.Base(doc.Rel), Repo: src.Name,
			File: filepath.Join(src.Dir, doc.Rel), Text: doc.Text,
		})
		for _, target := range dict.Mentions(doc.Text) {
			edges = append(edges, store.Edge{Src: id, Dst: target, Kind: "MENTIONS", Evidence: filepath.Join(src.Dir, doc.Rel)})
		}
	}
	return nodes, edges
}
