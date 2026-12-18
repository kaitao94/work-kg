package sessions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// 增量抽取：Claude Code 的会话 jsonl 只追加。缓存记下上次抽到的字节偏移（只算到最后一个完整行）和这段前缀的哈希；
// 下次文件只是变长时，只把偏移之后的新消息（带一小段前文作上下文）送去抽，新条目接在该会话已有条目后面；
// 文件变短或前缀哈希对不上（被改写）才整段重抽。

// 抽取方式
const (
	ModeSkip = "skip" // 没有新的完整行
	ModeTail = "tail" // 只抽新增尾段
	ModeFull = "full" // 整段（重）抽
)

// TailContextChars 是尾段抽取时附带的前文长度（字符）：让模型看懂新消息在接什么话，但不从前文抽条目。
const TailContextChars = 2000

// Plan 是一个会话这次怎么抽。
type Plan struct {
	Mode   string
	From   int    // ModeTail：已抽到的 jsonl 行号（只抽 Line > From 的消息）
	Offset int64  // 本次读到的最后一个完整行的末尾偏移
	Hash   string // data[:Offset] 的 sha256
}

func completeLen(data []byte) int64 { return int64(bytes.LastIndexByte(data, '\n') + 1) }

func hashPrefix(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// PlanUpdate 按缓存与当前文件内容决定抽取方式。
// 旧版缓存（12-04 前，只记了 size/mtime）：把 size 当已抽偏移，且要求 size 处正好是行尾；没有前缀哈希可核，按 jsonl 只追加处理。
func PlanUpdate(e CacheEntry, cached bool, data []byte) Plan {
	end := completeLen(data)
	p := Plan{Mode: ModeFull, Offset: end, Hash: hashPrefix(data[:end])}
	if !cached {
		return p
	}
	off, verify := e.Offset, e.PrefixHash != ""
	if off == 0 && !verify {
		off = e.Size
		if off <= 0 || off > end || data[off-1] != '\n' {
			return p
		}
	}
	if off > end { // 文件变短：被截断或改写
		return p
	}
	if verify && hashPrefix(data[:off]) != e.PrefixHash { // 前缀变了：被改写
		return p
	}
	if off == end {
		p.Mode = ModeSkip
		return p
	}
	p.Mode, p.From = ModeTail, bytes.Count(data[:off], []byte{'\n'})
	return p
}

func renderMsg(m Msg) string {
	role := "用户"
	if m.Role == "assistant" {
		role = "助手"
	}
	return "[L" + strconv.Itoa(m.Line) + " " + role + "] " + m.Text + "\n\n"
}

// chunkMsgs 按消息边界切段，每段不超过 maxChars（单条超长的独占一段）。返回每段的起始下标与正文。
func chunkMsgs(msgs []Msg, maxChars int) (starts []int, out []string) {
	var b strings.Builder
	start := 0
	for i, m := range msgs {
		entry := renderMsg(m)
		if b.Len() > 0 && b.Len()+len(entry) > maxChars {
			starts, out = append(starts, start), append(out, b.String())
			b.Reset()
			start = i
		}
		b.WriteString(entry)
	}
	if b.Len() > 0 {
		starts, out = append(starts, start), append(out, b.String())
	}
	return starts, out
}

// tailContext 取 msgs[:upto] 末尾约 n 个字符作前文。
func tailContext(msgs []Msg, upto, n int) string {
	var parts []string
	size := 0
	for i := upto - 1; i >= 0 && size < n; i-- {
		e := renderMsg(msgs[i])
		parts = append([]string{e}, parts...)
		size += len([]rune(e))
	}
	r := []rune(strings.Join(parts, ""))
	if len(r) > n {
		r = r[len(r)-n:]
	}
	return string(r)
}

const (
	tailCtxHead = "【前文（已抽取过，只作上下文，不要从这里抽条目）】\n"
	tailNewHead = "【新增记录（只从这里抽取）】\n"
)

// TailChunks 把 Line > from 的消息切段；每段前面带该段之前约 TailContextChars 字的前文。没有新消息返回 nil。
func (s *Session) TailChunks(from, maxChars int) []string {
	out, _ := s.tailChunks(from, maxChars)
	return out
}

// tailChunks 同 TailChunks，另返回每段第一条新消息的行号。多段时第 k 段的「前文」里含第 k-1 段的新消息，
// 那些已由上一段抽过，所以每段的过滤下限是它自己第一条新消息的行号 - 1，不是整体的 from。
func (s *Session) tailChunks(from, maxChars int) (out []string, firstLines []int) {
	first := len(s.Msgs)
	for i, m := range s.Msgs {
		if m.Line > from {
			first = i
			break
		}
	}
	starts, chunks := chunkMsgs(s.Msgs[first:], maxChars)
	out = make([]string, len(chunks))
	firstLines = make([]int, len(chunks))
	for i, c := range chunks {
		firstLines[i] = s.Msgs[first+starts[i]].Line
		ctx := tailContext(s.Msgs, first+starts[i], TailContextChars)
		if ctx == "" {
			out[i] = tailNewHead + c
			continue
		}
		out[i] = tailCtxHead + ctx + "\n" + tailNewHead + c
	}
	return out, firstLines
}

// ExtractFunc 对一段精简稿抽条目（生产用 Extractor.Extract；测试用假实现）。
type ExtractFunc func(ctx context.Context, chunk string) ([]Item, error)

// UpdateResult 是一次增量更新的结果。
type UpdateResult struct {
	Entry  CacheEntry
	Mode   string
	Chunks int
	Chars  int // 送去抽取的字节数（含前文上下文）
	Calls  int
	New    int // 本次新增条目数
}

// Update 按 PlanUpdate 抽取并返回新的缓存条目。ex 为 nil 时只算要发多少（-dry），不调模型、Entry 原样返回。
// 出错时返回 err，调用方不要写缓存（下次重试）。
func Update(ctx context.Context, s *Session, data []byte, size, mtime int64, e CacheEntry, cached bool, maxChars int, ex ExtractFunc) (UpdateResult, error) {
	p := PlanUpdate(e, cached, data)
	res := UpdateResult{Mode: p.Mode, Entry: e}
	var chunks []string
	var firstLines []int // tail 模式：每段第一条新消息的行号
	switch p.Mode {
	case ModeFull:
		chunks = s.Chunks(maxChars)
	case ModeTail:
		chunks, firstLines = s.tailChunks(p.From, maxChars)
	}
	res.Chunks = len(chunks)
	for _, c := range chunks {
		res.Chars += len(c)
	}
	if ex == nil {
		return res, nil
	}
	var items []Item
	for k, c := range chunks {
		got, err := ex(ctx, c)
		res.Calls++
		if err != nil {
			return res, err
		}
		for _, it := range got {
			if p.Mode == ModeTail {
				// 下限 = 本段第一条新消息行号 - 1：前文里的（含上一段的新消息）都已抽过，丢掉
				if it.Line > 0 && it.Line < firstLines[k] {
					continue
				}
				if it.Line <= 0 {
					it.Line = firstLines[k]
				}
			}
			items = append(items, it)
		}
	}
	res.New = len(items)
	next := CacheEntry{Size: size, Mtime: mtime, Offset: p.Offset, PrefixHash: p.Hash}
	switch p.Mode {
	case ModeFull:
		next.Items = items
	default: // tail / skip：旧条目原样在前，新条目接在后面（节点序号接着排）
		next.Items = append(append([]Item(nil), e.Items...), items...)
	}
	res.Entry = next
	return res, nil
}
