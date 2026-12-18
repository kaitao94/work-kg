package today

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/kaitao94/work-kg/sessions"
)

// MaxTop 是「建议先做」最多几条。
const MaxTop = 3

// Pick 是一条「建议先做」：引用候选 Key，附理由与下一步。
type Pick struct {
	ID   string `json:"id"`
	Why  string `json:"why"`
	Next string `json:"next_action"`
}

// RankInput 是排序的输入。
type RankInput struct {
	Today     string
	Cands     []Candidate
	NewPeople []PersonStat
	Evidence  map[string][]string // 新人员姓名 → 提到他的抽取条目（给角色推断用，不含聊天原文）
}

// RankResult 是排序输出：Top 已按优先级排好；Roles 是新人员的角色推断。
type RankResult struct {
	Top    []Pick            `json:"top"`
	Roles  map[string]string `json:"roles"`
	Cached bool              `json:"-"`
}

// Ranker 给候选排序；真实实现调模型，测试里换成假的。
type Ranker interface {
	Rank(ctx context.Context, in RankInput, u *sessions.Usage) (RankResult, error)
	Name() string // 进缓存键
}

// ---------- 规则 ----------

var (
	reProdRisk = regexp.MustCompile(`(?i)正式服|正式库|正式环境|线上|生产|release|\bprod\b|🔴`)
	reBlocking = regexp.MustCompile(`(?i)阻塞|卡点|卡在|挡着|blocked`)
)

// RuleScore 按用户定的五级规则打分：①别人在等我且已等 ≥1 天 ②正式服 / 线上风险 ③我的 PR 有冲突或评审反馈
// ④阻塞我自己功能线（台账 / 记忆里等我拍板的、写了卡点的）⑤其它。可能已处理的沉底。返回分数与一句理由。
func RuleScore(c Candidate) (int, string) {
	score, why := 100, "其它待办"
	switch {
	case c.Waiting && c.Days >= 1:
		score, why = 500+min(c.Days, 30), fmt.Sprintf("%s 已经等了 %d 天", whoText(c.Who, "对方"), c.Days)
	case reProdRisk.MatchString(c.Title):
		score, why = 400, "涉及正式服 / 线上"
	case c.Kind == KindPRConflict || c.Kind == KindPRFeedback:
		score, why = 300, "我的 PR 有冲突或新反馈，不处理合不进去"
	case c.Decision || reBlocking.MatchString(c.Title):
		score, why = 200, "等我拍板，功能线卡在这"
	case c.Waiting:
		score, why = 150, whoText(c.Who, "对方")+" 在等我"
	}
	if c.FollowUp != "" {
		score -= 1000 // 沉到所有未处理项之下（最高档 530 - 1000 < 0 < 最低档 100）
		why = "后续聊天看起来已处理，核对一下即可"
	}
	return score, why
}

func whoText(who []string, def string) string {
	if len(who) == 0 {
		return def
	}
	return strings.Join(who, "、")
}

// RuleRank 按 RuleScore 降序，同分等得久的在前，再按 Key 原顺序（稳定）。
func RuleRank(cands []Candidate) []Candidate {
	out := append([]Candidate(nil), cands...)
	sort.SliceStable(out, func(i, j int) bool {
		si, _ := RuleScore(out[i])
		sj, _ := RuleScore(out[j])
		if si != sj {
			return si > sj
		}
		return out[i].Days > out[j].Days
	})
	return out
}

// DefaultNext 是规则兜底的「下一步」。
func DefaultNext(c Candidate) string {
	switch c.Kind {
	case KindWaiting:
		return "回复" + whoText(c.Who, "对方") + "（" + c.Where + "）"
	case KindTodo:
		return "打开原消息确认范围后推进"
	case KindPRConflict:
		return "在 " + c.Where + " 解冲突后推送"
	case KindPRFeedback:
		return "看 " + c.Where + " 的新反馈，逐条取证后回复"
	case KindPRMerge:
		return "确认 head 未变后合并 " + c.Where
	case KindPRReview:
		return "评审 " + c.Where
	case KindPRError:
		return "手动跑 pr-board.py 看是哪个 PR 查不到"
	case KindLedger:
		return "打开「" + c.Where + "」台账这一行拍板"
	case KindMemory:
		return "核对「" + c.Where + "」现状，过期就更新记忆"
	case KindSession:
		return "回到会话「" + c.Where + "」收尾"
	}
	return "打开出处确认"
}

// RuleTop 是规则兜底的「建议先做」：分数最高的 MaxTop 条（可能已处理的不进）。
func RuleTop(cands []Candidate) []Pick {
	var out []Pick
	for _, c := range RuleRank(cands) {
		if len(out) == MaxTop {
			break
		}
		if c.FollowUp != "" {
			continue
		}
		_, why := RuleScore(c)
		out = append(out, Pick{ID: c.Key, Why: why, Next: DefaultNext(c)})
	}
	return out
}

// ValidatePicks 只留引用了真实候选的、不重复的、最多 MaxTop 条；理由 / 下一步缺的用规则补。
// 模型编造的 id 一律丢掉，宁缺不错。
func ValidatePicks(picks []Pick, cands []Candidate) []Pick {
	byKey := map[string]Candidate{}
	for _, c := range cands {
		byKey[c.Key] = c
	}
	seen := map[string]bool{}
	var out []Pick
	for _, p := range picks {
		p.ID = strings.TrimSpace(p.ID)
		c, ok := byKey[p.ID]
		if !ok || seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		if strings.TrimSpace(p.Why) == "" {
			_, p.Why = RuleScore(c)
		}
		if strings.TrimSpace(p.Next) == "" {
			p.Next = DefaultNext(c)
		}
		out = append(out, p)
		if len(out) == MaxTop {
			break
		}
	}
	return out
}

// ---------- 模型 ----------

// rankPromptVersion 改提示词或 schema 时 +1，旧缓存失效。
const rankPromptVersion = "today-v1"

// MaxModelCands 是发给模型的候选上限（按规则分取前这么多，控制输入长度）。
const MaxModelCands = 60

// RankSystemPrompt 是排序提示词；me 是「我」的说明。
func RankSystemPrompt(me string) string {
	return `你在帮一位后端负责人排今天的工作顺序。他是 MyVitals 后端负责人（4.0 维护、5.0 A 版已上线、B 版 Vela 开发中），文中「我」= ` + me + `。
下面是今天的候选事项，每行开头是 id。挑出最该先做的最多 3 件，按优先级从高到低：
① 别人在等我且已等 ≥1 天 ② 正式服 / 线上风险 ③ 我的 PR 有冲突或评审反馈 ④ 阻塞我自己功能线的事 ⑤ 其它。
同级时等得久的、影响别人的优先；标了「可能已处理」的放最后，一般不选。

规则：
- 只能引用候选里的 id，不得编造事项、人名、PR 号；候选里没有的信息不写
- why：一句话说清为什么先做，结论先行、业务话，不超过 40 字
- next_action：一个具体动作（找谁、打开哪个 PR、回复什么、在哪拍板），不超过 40 字
- 候选不足 3 件就只给这么多；没有候选返回空数组

另：「新人员」列表里每人给一个角色推断（不超过 15 字），依据只能是给出的群名和条目；看不出就写「看不出」。`
}

// RankPayload 把候选与新人员拼成用户消息（每行一个候选，只有抽取后的一句话，不含聊天原文）。
func RankPayload(in RankInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "今天：%s\n\n候选：\n", in.Today)
	for _, c := range in.Cands {
		tags := []string{c.Source}
		if c.Waiting {
			tags = append(tags, "别人在等我")
		}
		if c.Decision {
			tags = append(tags, "等我拍板")
		}
		if c.Days >= 0 {
			tags = append(tags, fmt.Sprintf("%d 天前", c.Days))
		}
		if c.FollowUp != "" {
			tags = append(tags, "可能已处理")
		}
		who := ""
		if len(c.Who) > 0 {
			who = "（" + strings.Join(c.Who, "、") + "）"
		}
		also := ""
		if len(c.Also) > 0 {
			also = " · 另见 " + strings.Join(c.Also, "；")
		}
		fmt.Fprintf(&b, "%s [%s] %s%s · %s%s\n", c.Key, strings.Join(tags, "/"), Trunc(c.Title, 160), who, c.Where, also)
	}
	if len(in.NewPeople) > 0 {
		b.WriteString("\n新人员：\n")
		for _, p := range in.NewPeople {
			fmt.Fprintf(&b, "- %s · 群：%s", p.Name, strings.Join(p.Groups, "、"))
			if ev := in.Evidence[p.Name]; len(ev) > 0 {
				fmt.Fprintf(&b, " · 条目：%s", strings.Join(ev, "；"))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

var rankSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"top", "roles"},
	"properties": map[string]any{
		"top": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"id", "why", "next_action"},
				"properties": map[string]any{
					"id":          map[string]any{"type": "string"},
					"why":         map[string]any{"type": "string"},
					"next_action": map[string]any{"type": "string"},
				},
			},
		},
		"roles": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"name", "role"},
				"properties": map[string]any{
					"name": map[string]any{"type": "string"},
					"role": map[string]any{"type": "string"},
				},
			},
		},
	},
}

// ModelRanker 复用会话抽取的网关客户端调一次模型。
type ModelRanker struct {
	X  *sessions.Extractor
	Me string
}

func (m ModelRanker) Name() string { return m.X.Model() + "|" + RankSystemPrompt(m.Me) }

func (m ModelRanker) Rank(ctx context.Context, in RankInput, u *sessions.Usage) (RankResult, error) {
	raw, err := m.X.JSON(ctx, RankSystemPrompt(m.Me), RankPayload(in), rankSchema, u)
	if err != nil {
		return RankResult{}, err
	}
	return ParseRankOutput(raw)
}

// ParseRankOutput 解析模型的结构化输出。
func ParseRankOutput(raw []byte) (RankResult, error) {
	var out struct {
		Top   []Pick `json:"top"`
		Roles []struct {
			Name string `json:"name"`
			Role string `json:"role"`
		} `json:"roles"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return RankResult{}, fmt.Errorf("解析排序输出: %w", err)
	}
	res := RankResult{Top: out.Top, Roles: map[string]string{}}
	for _, r := range out.Roles {
		if r.Name != "" && r.Role != "" {
			res.Roles[r.Name] = r.Role
		}
	}
	return res, nil
}

// CachedRanker 按内容哈希缓存排序结果（键含提示词版本、Ranker 名（模型 + 提示词）、输入全文）：
// 同一天重跑、候选没变就不再花钱。缓存只存排序输出（id + 理由），不存候选正文。
type CachedRanker struct {
	R    Ranker
	Path string
}

func (c CachedRanker) Name() string { return c.R.Name() }

// RankCacheKey 是缓存键。
func RankCacheKey(name string, in RankInput) string {
	h := sha256.Sum256([]byte(rankPromptVersion + "\x00" + name + "\x00" + RankPayload(in)))
	return hex.EncodeToString(h[:])
}

func (c CachedRanker) Rank(ctx context.Context, in RankInput, u *sessions.Usage) (RankResult, error) {
	key := RankCacheKey(c.R.Name(), in)
	cache := map[string]RankResult{}
	if b, err := os.ReadFile(c.Path); err == nil {
		_ = json.Unmarshal(b, &cache)
	}
	if r, ok := cache[key]; ok {
		r.Cached = true
		return r, nil
	}
	r, err := c.R.Rank(ctx, in, u)
	if err != nil {
		return r, err
	}
	// 只留最近的若干条，免得缓存无限长
	if len(cache) > 60 {
		cache = map[string]RankResult{}
	}
	cache[key] = r
	if c.Path != "" {
		if err := os.MkdirAll(filepath.Dir(c.Path), 0o755); err == nil {
			if b, err := json.Marshal(cache); err == nil {
				tmp := c.Path + ".tmp"
				if os.WriteFile(tmp, b, 0o600) == nil {
					_ = os.Rename(tmp, c.Path)
				}
			}
		}
	}
	return r, nil
}
