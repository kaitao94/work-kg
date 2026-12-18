// Package today 每天生成「我今天要干什么」清单：别人在等我 / 建议先做 / 其余待办 / 昨日进度 /
// 挂着等我拍板 / 人员动态，写成一份短行日报 + 一份给飞书推送用的 JSON。
//
// 数据源（聊天抽取、PR 看板、台账、记忆在途、git 进度、会话待办、飞书群成员）各自是一个可注入的接口，
// 单源失败只记进「数据源状态」，不阻断整体。排序调一次模型（只许引用候选 id），模型失败退回纯规则排序。
package today

import (
	"time"
	"unicode/utf8"
)

// DateLayout 与 chats 一致。
const DateLayout = "2006-01-02"

// 候选来源（日报「其余待办」按它分组）。
const (
	SrcChat    = "聊天"
	SrcPR      = "PR"
	SrcLedger  = "台账"
	SrcMemory  = "记忆在途"
	SrcSession = "会话"
)

// 候选细类。
const (
	KindWaiting    = "waiting"     // 聊天里别人在等我
	KindTodo       = "todo"        // 聊天里我的待办
	KindPRConflict = "pr-conflict" // 我的 PR 有冲突
	KindPRFeedback = "pr-feedback" // 我的 PR 有新反馈
	KindPRMerge    = "pr-merge"    // 我的 PR 已批准可合
	KindPRReview   = "pr-review"   // 别人的 PR 等我审 / 复核
	KindPRError    = "pr-error"    // 看板查询失败
	KindLedger     = "ledger"      // 台账待用户
	KindMemory     = "memory"      // 记忆在途待办
	KindSession    = "session"     // 会话里留下的待办
)

// Link 是一条可点的出处。
type Link struct {
	Text string `json:"text"`
	URL  string `json:"url"`
}

// Candidate 是汇总后的一件事；Key 是给模型引用的 id（c1、c2…）。
type Candidate struct {
	Key      string
	Source   string
	Kind     string
	Title    string   // 一句话
	Who      []string // 涉及的人（展示名，不含本人）
	Where    string   // 会话名 / 仓 / 话题
	Since    string   // 起始日期 YYYY-MM-DD；空 = 不知道
	Days     int      // today - Since；Since 空时为 -1
	Links    []Link
	Waiting  bool     // 别人在等我
	Decision bool     // 挂着等我拍板（台账 / 记忆）
	FollowUp string   // 后续聊天里看起来已处理的依据；非空即「可能已处理」
	Sources  []string // 跨来源合并后的全部来源（主来源在前）；没合并过为空
	Also     []string // 合并进来的其它来源条目「来源：标题」

	// 事项跟踪用的来源身份（不进模型、不进日报 JSON）
	NodeID   string      // 聊天 / 会话：图节点 id
	ConvHash string      // 聊天：会话哈希
	File     string      // 台账 / 会话 / 记忆：文件路径
	Line     int         // 台账 / 会话：行号
	Text     string      // 台账：整行原文（Title 截断过）
	Parts    []Candidate // 跨来源合并前的各条（含主条目）；没合并过为空
}

// PartsOrSelf 是合并前的各条；没合并过就是它自己。
func (c Candidate) PartsOrSelf() []Candidate {
	if len(c.Parts) == 0 {
		return []Candidate{c}
	}
	return c.Parts
}

// ChatItem 是图里一条聊天抽取条目（kind=chatitem）解析后的样子。
type ChatItem struct {
	ID        string
	Date      string // 来源日期（chats-<日期>）
	ConvHash  string // 节点 id 里的会话哈希：同会话判定用
	Conv      string // 会话名
	ConvKind  string // 飞书群 / 飞书单聊 / 微信…
	Kind      string // waiting / todo / decision / conclusion / question
	Text      string
	Owner     string
	Time      string
	People    []string // 相关人原文（不含本人）
	PersonIDs []string // MENTIONS 边（含依据消息的发言人）
	Refs      []string
	Link      string
	ChatID    string // 从飞书链接里取的 openChatId
	FollowUp  string // 后续同会话的结论 / 决策（可能已处理）
	FollowOn  string // FollowUp 那条的日期（YYYY-MM-DD）
}

// BoardPR 是 pr-board 汇总里的一行，或 gh 搜到的「请我评审」。
type BoardPR struct {
	Section string // mine / reviewed / requested
	Repo    string // owner/name
	Num     int
	Status  string
	Author  string // GitHub 登录名（mine 节为空）
	Title   string
	Created string // YYYY-MM-DD（只有 requested 有）
}

// LedgerLine 是台账里一行「待用户」。
type LedgerLine struct {
	Path  string
	Line  int
	Topic string
	Text  string
	Date  string // 该行所属日期（行内日期或向上最近的日期）
}

// MemoryLine 是 MEMORY.md「在途状态」里含「待」的一行。
type MemoryLine struct {
	Title string
	File  string // 相对 MEMORY.md 的文件名
	Desc  string
	Line  int
}

// Commit 是一条提交。
type Commit struct {
	Hash, Subject string
}

// RepoProgress 是一个仓昨天的提交。
type RepoProgress struct {
	Repo    string
	Commits []Commit
}

// MergedPR 是昨天合并的我的 PR。
type MergedPR struct {
	Repo  string `json:"repo"`
	Num   int    `json:"number"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

// Progress 是昨日进度。
type Progress struct {
	Repos    []RepoProgress
	Merged   []MergedPR
	Problems []string // 单仓失败等，进数据源状态备注
}

// SessionTodo 是会话里留下、后文没被结论覆盖的待办。
type SessionTodo struct {
	Session string // 会话标题
	Topic   string
	Text    string
	File    string
	Line    int
	Active  string // 会话最近活跃日期
	NodeID  string // 图里这条待办的节点 id（decision:<会话>:<序号>）
}

// SessItem 是一个会话里抽出的条目（判断待办有没有被后文覆盖用）。
type SessItem struct {
	ID    string
	Kind  string // todo / decision / conclusion
	Topic string
	Text  string
	Line  int
}

// PersonStat 是人员动态里的一个人。
type PersonStat struct {
	Name     string   `json:"name"`
	ID       string   `json:"id,omitempty"`
	Groups   []string `json:"groups,omitempty"`
	Mentions int      `json:"mentions"`
	Role     string   `json:"role,omitempty"` // 推断
}

// SourceStatus 是一个数据源这次跑得怎样。
type SourceStatus struct {
	Name  string `json:"name"`
	OK    bool   `json:"ok"`
	Count int    `json:"count"`
	Note  string `json:"note,omitempty"`
}

// DaysBetween 是 from 到 to 的整天数（YYYY-MM-DD）；格式不对返回 -1。
func DaysBetween(from, to string) int {
	a, err1 := time.Parse(DateLayout, from)
	b, err2 := time.Parse(DateLayout, to)
	if err1 != nil || err2 != nil {
		return -1
	}
	return int(b.Sub(a).Hours() / 24)
}

// AddDays 给 YYYY-MM-DD 加减天数；格式不对返回原串。
// PrevWorkday 是 day 之前最近的工作日（周一 → 上周五，周日 / 周六 → 周五），时分秒与时区沿用 day。
// 「昨日进度」从它的 0 点算起，周一的清单就能覆盖周五~周日。不认法定节假日。
func PrevWorkday(day time.Time) time.Time {
	p := day.AddDate(0, 0, -1)
	for p.Weekday() == time.Saturday || p.Weekday() == time.Sunday {
		p = p.AddDate(0, 0, -1)
	}
	return p
}

func AddDays(date string, n int) string {
	d, err := time.Parse(DateLayout, date)
	if err != nil {
		return date
	}
	return d.AddDate(0, 0, n).Format(DateLayout)
}

// Trunc 按字符截断，超出加省略号。
func Trunc(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
