package chats

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/kaitao94/work-kg/people"
)

// Feishu 是飞书数据源；真实实现走 feishu-gw CLI，测试里换成假的。
type Feishu interface {
	// Conversations 列出当前用户的全部会话（含单聊）。
	Conversations(ctx context.Context) ([]ChatMeta, error)
	// Messages 取 [start, end) 内的消息，按时间升序；超过 max 条只留最近 max 条，dropped 是被丢掉条数的下限。
	Messages(ctx context.Context, chatID string, start, end time.Time, max int) (msgs []Message, dropped int, err error)
}

// FeishuGW 用本机已登录（用户身份）的 feishu-gw CLI 读会话与消息。
type FeishuGW struct {
	Run people.Runner
	Loc *time.Location
}

// maxPages 防止分页游标异常时死循环。
const maxPages = 50

func (g FeishuGW) run() people.Runner {
	if g.Run == nil {
		return people.ExecRunner
	}
	return g.Run
}

// Conversations 分页读 `feishu-gw im conversations list` 直到 has_more=false。
func (g FeishuGW) Conversations(ctx context.Context) ([]ChatMeta, error) {
	var all []ChatMeta
	token := ""
	for page := 0; page < maxPages; page++ {
		args := []string{"im", "conversations", "list", "--page_size:int=100", "--format=compact"}
		if token != "" {
			args = append(args, "--page_token="+token)
		}
		out, err := g.run()(ctx, "feishu-gw", args...)
		if err != nil {
			return nil, fmt.Errorf("飞书会话列表: %w", err)
		}
		var res struct {
			Chats     []ChatMeta `json:"chats"`
			HasMore   bool       `json:"has_more"`
			PageToken string     `json:"page_token"`
		}
		if err := json.Unmarshal(out, &res); err != nil {
			return nil, fmt.Errorf("解析飞书会话列表: %w", err)
		}
		all = append(all, res.Chats...)
		if !res.HasMore || res.PageToken == "" {
			return all, nil
		}
		token = res.PageToken
	}
	return all, fmt.Errorf("飞书会话列表超过 %d 页仍未结束，已截断", maxPages)
}

type gwMessage struct {
	CreateTime string `json:"create_time"`
	Sender     struct {
		Name       string `json:"name"`
		SenderType string `json:"sender_type"`
	} `json:"sender"`
	MsgType string          `json:"msg_type"`
	Content string          `json:"content"`
	Link    string          `json:"message_app_link"`
	Deleted json.RawMessage `json:"deleted"`
}

// Messages 走 op biz.im.messages.list：start/end 限定当天窗口，sort=desc 从最新往前翻页，
// 攒够 max+1 条（能判断超限）或翻完即停，再倒成升序。
func (g FeishuGW) Messages(ctx context.Context, chatID string, start, end time.Time, max int) ([]Message, int, error) {
	loc := g.Loc
	if loc == nil {
		loc = Location()
	}
	var raw []gwMessage
	token, more := "", false
	for page := 0; page < maxPages; page++ {
		args := []string{"call", "biz.im.messages.list", "--chat_id=" + chatID,
			"--start=" + start.Format(time.RFC3339), "--end=" + end.Format(time.RFC3339),
			"--sort=desc", "--page_size:int=50", "--format=compact"}
		if token != "" {
			args = append(args, "--page_token="+token)
		}
		out, err := g.run()(ctx, "feishu-gw", args...)
		if err != nil {
			return nil, 0, fmt.Errorf("读消息: %w", err)
		}
		var res struct {
			Messages  []gwMessage `json:"messages"`
			HasMore   bool        `json:"has_more"`
			PageToken string      `json:"page_token"`
		}
		if err := json.Unmarshal(out, &res); err != nil {
			return nil, 0, fmt.Errorf("解析消息: %w", err)
		}
		raw = append(raw, res.Messages...)
		more = res.HasMore && res.PageToken != ""
		if !more || (max > 0 && len(raw) > max) {
			break
		}
		token = res.PageToken
	}
	var msgs []Message
	for _, m := range raw {
		if isTrue(m.Deleted) {
			continue
		}
		t, err := parseCreateTime(m.CreateTime, loc)
		if err != nil || t.Before(start) || !t.Before(end) {
			continue // 网关时间口径对不上窗口时以本地判断为准，宁缺不错日
		}
		msgs = append(msgs, Message{
			Time: t, Sender: m.Sender.Name, SenderType: m.Sender.SenderType, MsgType: m.MsgType,
			Content: NormalizeContent(m.MsgType, m.Content), Link: m.Link,
		})
	}
	sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].Time.Before(msgs[j].Time) })
	kept, dropped := CapLatest(msgs, max)
	if dropped == 0 && more {
		dropped = 1 // 没翻完：至少还有更早的
	}
	return kept, dropped, nil
}

func isTrue(r json.RawMessage) bool {
	s := strings.Trim(strings.ToLower(string(r)), `"`)
	return s == "true"
}

func parseCreateTime(s string, loc *time.Location) (time.Time, error) {
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02 15:04:05", time.RFC3339} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析消息时间 %q", s)
}

// PRLookup 查 PR 状态；真实实现走 gh CLI。
type PRLookup interface {
	PR(ctx context.Context, repo string, num int) (state, title string, err error)
}

// GhPR 用 `gh pr view <N> -R <owner/repo> --json state,title` 查 PR。
type GhPR struct{ Run people.Runner }

func (g GhPR) PR(ctx context.Context, repo string, num int) (string, string, error) {
	run := g.Run
	if run == nil {
		run = people.ExecRunner
	}
	out, err := run(ctx, "gh", "pr", "view", fmt.Sprint(num), "-R", repo, "--json", "state,title")
	if err != nil {
		return "", "", err
	}
	var res struct {
		State string `json:"state"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return "", "", fmt.Errorf("解析 gh pr view: %w", err)
	}
	return res.State, res.Title, nil
}
