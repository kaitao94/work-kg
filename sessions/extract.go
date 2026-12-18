package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// Item 是从会话里抽出的一条决策 / 结论 / 待办。
type Item struct {
	Kind  string `json:"kind"`  // decision / conclusion / todo
	Topic string `json:"topic"` // 业务话题，短语
	Text  string `json:"text"`  // 一句话内容，含关键依据
	Line  int    `json:"line"`  // 出处行号（取精简稿里的 L 号）
}

// Usage 累计 token 用量，用于估算花费。
type Usage struct {
	Input, Output, Calls int64
}

// Extractor 调 Claude 做抽取。
type Extractor struct {
	client anthropic.Client
	model  string
}

// NewExtractor 用显式的网关地址与令牌建客户端（不读进程环境里可能残留的 ANTHROPIC_API_KEY）。
func NewExtractor(baseURL, authToken, model string) *Extractor {
	c := anthropic.NewClient(option.WithBaseURL(baseURL), option.WithAuthToken(authToken))
	return &Extractor{client: c, model: model}
}

// Model 返回调用的模型名（聊天抽取的缓存键要带上它，换模型后旧缓存失效）。
func (e *Extractor) Model() string { return e.model }

const systemPrompt = `你在整理一位后端工程师与 AI 编码助手的工作会话记录，抽出以后还用得上的知识，供日后按话题检索。

只抽三类：
- decision：用户拍板或双方定下的做法、取舍、规则（例：「线上只许纯 DML」「console 不走 dev-workflow」）
- conclusion：排查或调研得出的事实结论（例：「15s 断连是 Envoy 网关切的 SSE」「A 表的 user_id 是驼峰列」）
- todo：明确留下、尚未完成的事（例：「正式库 019 迁移须在打 tag 前执行」）

规则：
- 每条 text 一句话讲清，带上关键对象名（表名、接口路径、PR 号、服务名、函数名）原样保留，不要翻译
- topic 是 2–8 个字的业务话题名
- line 填该条依据所在的 [L数字] 里的数字
- 过程性对话、工具输出、寒暄、已被后文推翻的方案都不要；没有可抽的就返回空数组
- 只依据记录内容，不补充记录里没有的信息`

var itemsSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"items"},
	"properties": map[string]any{
		"items": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"kind", "topic", "text", "line"},
				"properties": map[string]any{
					"kind":  map[string]any{"type": "string", "enum": []string{"decision", "conclusion", "todo"}},
					"topic": map[string]any{"type": "string"},
					"text":  map[string]any{"type": "string"},
					"line":  map[string]any{"type": "integer"},
				},
			},
		},
	},
}

// Extract 对一段精简稿调用一次模型，返回结构化条目。
func (e *Extractor) Extract(ctx context.Context, chunk string, u *Usage) ([]Item, error) {
	raw, err := e.JSON(ctx, systemPrompt, "会话记录如下：\n\n"+chunk, itemsSchema, u)
	if err != nil {
		return nil, err
	}
	var out struct {
		Items []Item `json:"items"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse output: %w", err)
	}
	return out.Items, nil
}

// JSON 发一次结构化输出调用（低 effort），返回模型给出的 JSON 文本并累计用量。
// 会话抽取与每日聊天抽取共用这一个客户端与错误处理。
func (e *Extractor) JSON(ctx context.Context, system, user string, schema map[string]any, u *Usage) ([]byte, error) {
	resp, err := e.client.Messages.New(ctx, anthropic.MessageNewParams{
		Model:     anthropic.Model(e.model),
		MaxTokens: 16000,
		System:    []anthropic.TextBlockParam{{Text: system}},
		OutputConfig: anthropic.OutputConfigParam{
			Effort: anthropic.OutputConfigEffortLow, // 抽取是阅读整理，不需要深推理
			Format: anthropic.JSONOutputFormatParam{Schema: schema},
		},
		Messages: []anthropic.MessageParam{
			anthropic.NewUserMessage(anthropic.NewTextBlock(user)),
		},
	})
	if err != nil {
		var apiErr *anthropic.Error
		if errors.As(err, &apiErr) {
			return nil, fmt.Errorf("claude api %d: %w", apiErr.StatusCode, err)
		}
		return nil, fmt.Errorf("claude call: %w", err)
	}
	u.Calls++
	u.Input += resp.Usage.InputTokens
	u.Output += resp.Usage.OutputTokens
	switch resp.StopReason {
	case anthropic.StopReasonRefusal:
		return nil, fmt.Errorf("refusal: %s", resp.StopDetails.Category)
	case anthropic.StopReasonMaxTokens:
		return nil, errors.New("hit max_tokens")
	}
	var b strings.Builder
	for _, block := range resp.Content {
		if t, ok := block.AsAny().(anthropic.TextBlock); ok {
			b.WriteString(t.Text)
		}
	}
	return []byte(b.String()), nil
}
