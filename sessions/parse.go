// Package sessions 解析 Claude Code 会话记录（~/.claude/projects/*/*.jsonl），
// 压成「行号 + 角色 + 正文」的精简稿，再交给模型抽取决策 / 结论 / 待办。
package sessions

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Msg 是会话里一条用户或助手的可读正文。
type Msg struct {
	Line int    // jsonl 行号（1 起），抽取结果据此回到原文
	Role string // user / assistant
	Text string
}

// Session 是一个会话文件的精简内容。
type Session struct {
	ID    string
	Path  string
	Cwd   string
	Start string // 第一条消息时间戳
	Msgs  []Msg
}

const maxMsgChars = 2000 // 单条消息截断长度：长输出多是贴进来的日志 / 代码，决策信息在前文

var reminderRe = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>|<local-command-[a-z]+>.*?</local-command-[a-z]+>|<command-[a-z-]+>.*?</command-[a-z-]+>`)

type rawLine struct {
	Type      string          `json:"type"`
	IsMeta    bool            `json:"isMeta"`
	Cwd       string          `json:"cwd"`
	Timestamp string          `json:"timestamp"`
	Message   json.RawMessage `json:"message"`
}

type rawMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type rawBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Parse 读一个会话文件，只保留用户输入与助手可见文字（丢掉工具调用 / 工具结果 / 系统提醒）。
func Parse(path string) (*Session, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseBytes(path, data)
}

// ParseBytes 从已读出的文件内容解析；只解析到最后一个换行（正在写的半行不收，留给下次），
// 这样增量抽取的字节偏移与消息行号对得上。
func ParseBytes(path string, data []byte) (*Session, error) {
	data = data[:completeLen(data)]
	// ID 取文件名：续接 / 分叉出来的会话文件开头几行带的是父会话的 sessionId，取它会让两个文件撞成同一个 ID
	s := &Session{ID: strings.TrimSuffix(filepath.Base(path), ".jsonl"), Path: path}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	line := 0
	for sc.Scan() {
		line++
		var r rawLine
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		if s.Cwd == "" && r.Cwd != "" {
			s.Cwd = r.Cwd
		}
		if (r.Type != "user" && r.Type != "assistant") || r.IsMeta || len(r.Message) == 0 {
			continue
		}
		if s.Start == "" {
			s.Start = r.Timestamp
		}
		var m rawMessage
		if json.Unmarshal(r.Message, &m) != nil {
			continue
		}
		text := strings.TrimSpace(reminderRe.ReplaceAllString(contentText(m.Content), ""))
		if text == "" {
			continue
		}
		if len([]rune(text)) > maxMsgChars {
			text = string([]rune(text)[:maxMsgChars]) + " …(截断)"
		}
		s.Msgs = append(s.Msgs, Msg{Line: line, Role: r.Type, Text: text})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan %s: %w", path, err)
	}
	return s, nil
}

// contentText 取出 content 里的文字：字符串，或 type=text 的块（tool_use / tool_result / thinking 不要）。
func contentText(raw json.RawMessage) string {
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return str
	}
	var blocks []rawBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// Chunks 把会话切成若干段精简稿，每段不超过 maxChars 字符。
func (s *Session) Chunks(maxChars int) []string {
	_, out := chunkMsgs(s.Msgs, maxChars)
	return out
}

// Title 用第一条用户消息做会话标题。
func (s *Session) Title() string {
	for _, m := range s.Msgs {
		if m.Role == "user" {
			t := strings.Join(strings.Fields(m.Text), " ")
			if r := []rune(t); len(r) > 60 {
				t = string(r[:60]) + "…"
			}
			return t
		}
	}
	return s.ID
}
