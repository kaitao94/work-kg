package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaitao94/work-kg/docs"
)

// 聊天收件箱在文档来源目录之下时，kg docs 不得把聊天全文收成 doc 节点。
func TestExcludeInbox(t *testing.T) {
	root := t.TempDir()
	inbox := filepath.Join(root, "Documents", "work-kg-inbox")
	for _, d := range []string{inbox, filepath.Join(inbox, "done", "2026-12-17"), filepath.Join(root, "Documents", "笔记")} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(inbox, "2026-12-17-微信-张三.txt"), []byte("聊天全文"), 0o644)
	os.WriteFile(filepath.Join(inbox, "done", "2026-12-17", "2026-12-17-钉钉-李四.md"), []byte("聊天全文"), 0o644)
	os.WriteFile(filepath.Join(root, "Documents", "笔记", "周报.md"), []byte("正常文档"), 0o644)

	orig := []string{"ihealth"}
	src := docs.Source{Name: "documents", Dir: filepath.Join(root, "Documents"), MaxDepth: 3, Exclude: orig}

	// 不排除时确实会收进来（证明下面的断言不是空转）
	ds, _ := docs.Collect(src, "")
	if !hasRel(ds, "work-kg-inbox") {
		t.Fatalf("前提：不排除时收件箱文件会被收录，实际 %v", rels(ds))
	}

	got, skip := excludeInbox(src, inbox)
	if skip {
		t.Fatal("来源不是收件箱本身，不应整源跳过")
	}
	ds, _ = docs.Collect(got, "")
	if hasRel(ds, "work-kg-inbox") {
		t.Errorf("收件箱文件不应进 doc 节点：%v", rels(ds))
	}
	if !hasRel(ds, "周报.md") {
		t.Errorf("其它文档照常收录：%v", rels(ds))
	}
	if len(orig) != 1 || len(src.Exclude) != 1 {
		t.Error("不应改动调用方的 Exclude 切片")
	}

	// 尾部斜杠、相对写法也认
	if got, _ := excludeInbox(docs.Source{Dir: filepath.Join(root, "Documents") + "/"}, inbox+"/"); !contains(got.Exclude, "work-kg-inbox") {
		t.Errorf("路径规范化后应命中：%v", got.Exclude)
	}
	// 收件箱不在来源之下：不动
	other := docs.Source{Dir: filepath.Join(root, "dev-notes")}
	if got, skip := excludeInbox(other, inbox); skip || len(got.Exclude) != 0 {
		t.Errorf("无关来源不应加排除：%v %v", got.Exclude, skip)
	}
	// 来源就是收件箱：整源跳过
	if _, skip := excludeInbox(docs.Source{Dir: inbox}, inbox); !skip {
		t.Error("来源目录就是收件箱时应整源跳过")
	}
}

func hasRel(ds []docs.Doc, sub string) bool {
	for _, d := range ds {
		if strings.Contains(d.Rel, sub) {
			return true
		}
	}
	return false
}

func rels(ds []docs.Doc) []string {
	var out []string
	for _, d := range ds {
		out = append(out, d.Rel)
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
