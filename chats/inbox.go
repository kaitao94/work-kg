package chats

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// InboxFile 是收件箱里的一个文件（微信、钉钉聊天由用户粘贴成 txt / md，截图是 png / jpg）。
type InboxFile struct {
	Path  string
	Base  string
	Date  string
	Name  string // 会话名（文件名去掉日期与扩展名）
	Image bool
	Done  bool // 已在 done/<日期>/ 下（之前处理过；重跑同一天仍要读，否则整体替换会丢掉它）
}

// maxInboxRunes 是单个收件箱文件进精简稿的上限，超出只留末尾（对应飞书的 400 条上限）。
const maxInboxRunes = 40000

var textExts = map[string]bool{".txt": true, ".md": true}
var imageExts = map[string]bool{".png": true, ".jpg": true, ".jpeg": true}

// EnsureInbox 建收件箱与 done/ 子目录。
func EnsureInbox(dir string) error {
	return os.MkdirAll(filepath.Join(dir, "done"), 0o755)
}

// ListInbox 列出收件箱根目录的待处理文件与 done/<日期>/ 下已处理的文件；其它扩展名忽略。
func ListInbox(dir string, loc *time.Location) ([]InboxFile, error) {
	var out []InboxFile
	add := func(path string, done bool, doneDate string) error {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		base := filepath.Base(path)
		ext := strings.ToLower(filepath.Ext(base))
		if info.IsDir() || strings.HasPrefix(base, ".") || (!textExts[ext] && !imageExts[ext]) {
			return nil
		}
		date, name := InboxDate(base, info.ModTime(), loc)
		if done {
			date = doneDate // 归档目录名就是当初归属的日期
		}
		out = append(out, InboxFile{Path: path, Base: base, Date: date, Name: name, Image: imageExts[ext], Done: done})
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("读收件箱 %s: %w", dir, err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if err := add(filepath.Join(dir, e.Name()), false, ""); err != nil {
			return nil, err
		}
	}
	days, _ := os.ReadDir(filepath.Join(dir, "done"))
	for _, d := range days {
		if !d.IsDir() {
			continue
		}
		if _, err := time.Parse(DateLayout, d.Name()); err != nil {
			continue
		}
		files, err := os.ReadDir(filepath.Join(dir, "done", d.Name()))
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if err := add(filepath.Join(dir, "done", d.Name(), f.Name()), true, d.Name()); err != nil {
				return nil, err
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// InboxConv 把一个文本文件读成会话；超长只留末尾。
func InboxConv(dir string, f InboxFile) (*Conv, error) {
	b, err := os.ReadFile(f.Path)
	if err != nil {
		return nil, err
	}
	text := strings.ReplaceAll(string(b), "\r\n", "\n")
	dropped := 0
	if n := utf8.RuneCountInString(text); n > maxInboxRunes {
		r := []rune(text)
		dropped = n - maxInboxRunes
		text = string(r[dropped:])
	}
	archived := f.Path
	if !f.Done {
		archived = filepath.Join(dir, "done", f.Date, f.Base)
	}
	return &Conv{
		Key: "inbox:" + f.Base, Name: f.Name, Kind: InboxKind(f.Name), Date: f.Date,
		Raw: strings.TrimSpace(text), Dropped: dropped, File: archived, src: f.Path,
	}, nil
}

// archive 把处理成功的收件箱文件移到 done/<日期>/。已在 done 下的不动。
func archive(c *Conv) error {
	return moveFile(c.src, c.File)
}

// moveFile 把收件箱文件移到归档位置；目标已存在就不动并报错（不覆盖）。
func moveFile(src, dst string) error {
	if src == "" || src == dst {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("归档目标已存在：%s（未移动，请手动处理重名）", dst)
	}
	return os.Rename(src, dst)
}
