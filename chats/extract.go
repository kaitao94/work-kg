package chats

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kaitao94/work-kg/sessions"
)

// Item 是从一个「会话 × 日」里抽出的一条。
type Item struct {
	Kind   string   `json:"kind"`   // decision / todo / conclusion / waiting / question
	Text   string   `json:"text"`   // 一句话中文
	Owner  string   `json:"owner"`  // todo：谁做（我做 =「我」）；其它类型可空
	People []string `json:"people"` // 涉及的人名，照原文
	Refs   []string `json:"refs"`   // 仓名、PR 号、需求 / 话题关键词
	Msg    int      `json:"msg"`    // 依据消息的 [M序号]；收件箱为 0
}

// KindLabel 是条目类型的中文名。
var KindLabel = map[string]string{
	"decision": "决策", "todo": "待办", "conclusion": "结论", "waiting": "等我回复", "question": "未决问题",
}

// Extractor 把一份精简稿抽成条目；真实实现调模型，测试里换成假的。
type Extractor interface {
	Extract(ctx context.Context, transcript string, u *sessions.Usage) ([]Item, error)
	ModelName() string // 进缓存键：换模型不复用旧模型的抽取结果
}

// promptVersion 改提示词或 schema 时 +1，让旧缓存失效。
const promptVersion = "chats-v2"

// SystemPrompt 拼抽取提示词；me 是「我」的姓名与别名说明。
func SystemPrompt(me string) string {
	return `你在整理一位后端工程师某一天在一个工作聊天会话里的消息，抽出之后要跟进或要记住的工作条目。
文中的「我」= ` + me + `。

只抽五类：
- waiting：别人在等我做动作——回复、确认、评审或交付（@我 提问、请我看 PR、等我给结论）；我当天在同一会话里已回复解决的不算。
  反过来是我在等别人（对方说「我去确认，定了告诉你」）不算 waiting：对方要做的记 todo（owner 写对方），没结论的事记 question
- todo：明确要做、还没做完的事；owner 写谁做（我做写「我」，看不出写空串）
- decision：定下的做法、取舍、排期、分工
- conclusion：查清的事实、问题原因、结果
- question：提出了但当天没有结论的问题

规则：
- 只抽工作相关；寒暄、闲聊、表情、纯转发、机器人通知（晨会提醒、账单日报、CI / 部署通知）都跳过
- 不确定是不是工作条目、或看不懂上下文的，不抽；没有可抽的就返回空数组
- text 用一句中文讲清，带上关键对象名（仓名、PR 号、接口路径、表名、需求名、环境）原样保留，不要翻译
- people 填条目涉及的人名，照原文写（含提出人、负责人）；不要写「我」
- refs 填提到的仓名、PR 号（#123、仓名#123、PR 链接原样）、需求 / 话题关键词；没有就空数组
- msg 填最能作为依据那条消息的 [M序号] 里的数字；记录没有编号（粘贴文本）填 0
- 同一件事只抽一条；只依据记录内容，不补充记录里没有的信息`
}

var chatItemsSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"items"},
	"properties": map[string]any{
		"items": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"kind", "text", "owner", "people", "refs", "msg"},
				"properties": map[string]any{
					"kind":   map[string]any{"type": "string", "enum": []string{"decision", "todo", "conclusion", "waiting", "question"}},
					"text":   map[string]any{"type": "string"},
					"owner":  map[string]any{"type": "string"},
					"people": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"refs":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"msg":    map[string]any{"type": "integer"},
				},
			},
		},
	},
}

// ModelExtractor 用会话抽取同一套网关客户端调模型。
type ModelExtractor struct {
	X  *sessions.Extractor
	Me string
}

func (m ModelExtractor) ModelName() string { return m.X.Model() }

func (m ModelExtractor) Extract(ctx context.Context, transcript string, u *sessions.Usage) ([]Item, error) {
	raw, err := m.X.JSON(ctx, SystemPrompt(m.Me), "聊天记录如下：\n\n"+transcript, chatItemsSchema, u)
	if err != nil {
		return nil, err
	}
	var out struct {
		Items []Item `json:"items"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse output: %w", err)
	}
	var kept []Item
	for _, it := range out.Items {
		if KindLabel[it.Kind] != "" && strings.TrimSpace(it.Text) != "" {
			kept = append(kept, it)
		}
	}
	return kept, nil
}

// CacheKey 是 模型 + 精简稿 + 提示词 的内容哈希：同内容不重复花钱，改提示词或换模型自动失效。
func CacheKey(model, me, transcript string) string {
	h := sha256.Sum256([]byte(promptVersion + "\x00" + model + "\x00" + SystemPrompt(me) + "\x00" + transcript))
	return hex.EncodeToString(h[:])
}

// MaxConvFailures 是同一「会话 × 日」连续失败的次数上限：到了就不再重试，
// 否则一个坏会话会让那天永远不算成功，每次 -since-last 重跑 7 天、重复花钱。
const MaxConvFailures = 3

// Cache 是本地缓存（只存抽取条目与失败计数，不存聊天原文）。
type Cache struct {
	Items map[string][]Item `json:"items"` // 内容哈希 → 抽取结果
	Fails map[string]int    `json:"fails"` // 失败键（FailKey）→ 连续失败次数；成功一次就清掉
}

// NewCache 建空缓存。
func NewCache() *Cache { return &Cache{Items: map[string][]Item{}, Fails: map[string]int{}} }

// FailKey 是「会话 × 日」的失败计数键。
func FailKey(date, convKey string) string { return date + "|" + convKey }

// LoadCache 读缓存；文件不存在或损坏都当空缓存（旧格式的键不认，等于重抽一次）。
func LoadCache(p string) *Cache {
	c := NewCache()
	if b, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(b, c)
	}
	if c.Items == nil {
		c.Items = map[string][]Item{}
	}
	if c.Fails == nil {
		c.Fails = map[string]int{}
	}
	return c
}

// Save 原子写缓存。
func (c *Cache) Save(p string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// State 记最后一次成功处理的日期，供 -since-last 补跑。
type State struct {
	LastSuccess string `json:"last_success"`
}

// LoadState 读状态文件；不存在返回空状态。
func LoadState(p string) (State, error) {
	var s State
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("解析状态文件 %s: %w", p, err)
	}
	return s, nil
}

// SaveState 原子写状态文件。
func SaveState(p string, s State) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
