package people

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/kaitao94/work-kg/store"
)

// Matcher 把采集到的身份（git 作者名、邮箱、GitHub 登录名）对到 person id。
type Matcher map[string]string

// NewMatcher 用 id、姓名、别名、GitHub 登录名建索引；别名里写邮箱也行。
func NewMatcher(f *File) Matcher {
	m := Matcher{}
	for _, p := range f.People {
		for _, a := range append(append([]string{p.ID, p.Name}, p.Aliases...), p.GitHub...) {
			if a != "" {
				m[AliasKey(a)] = p.ID
			}
		}
	}
	return m
}

// Match 依次试：整串 → 邮箱前缀。对不上返回空。
func (m Matcher) Match(ident string) string {
	if id, ok := m[AliasKey(ident)]; ok {
		return id
	}
	if at := strings.IndexByte(ident, '@'); at > 0 {
		if id, ok := m[AliasKey(ident[:at])]; ok {
			return id
		}
	}
	return ""
}

// Tally 是某个身份在某仓的计数和最近一条证据。
type Tally struct {
	N      int
	Latest string // 最近一次的提交时间或 PR 号
}

// ParseGitLog 解析 `git log --format=%an%x09%ae%x09%as` 的输出，按「作者名\t邮箱」计数。
// git log 按时间倒序输出，所以每个作者第一次出现的日期就是最近一次。
func ParseGitLog(out string) map[string]*Tally {
	res := map[string]*Tally{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimSpace(line), "\t")
		if len(f) < 2 || f[0] == "" {
			continue
		}
		key := f[0] + "\t" + f[1]
		t := res[key]
		if t == nil {
			t = &Tally{}
			if len(f) >= 3 {
				t.Latest = f[2]
			}
			res[key] = t
		}
		t.N++
	}
	return res
}

type ghPR struct {
	Number int `json:"number"`
	Author struct {
		Login string `json:"login"`
	} `json:"author"`
	Reviews []struct {
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
	} `json:"reviews"`
}

// ParsePRs 解析 `gh pr list --json number,author,reviews` 的输出：每个登录名发起了几个 PR、评审了几个 PR
// （同一 PR 多次评审只算一次，自己评自己不算）。gh 按 PR 号倒序给，第一次见到的就是最近一个。
func ParsePRs(b []byte) (authored, reviewed map[string]*Tally, err error) {
	var prs []ghPR
	if err := json.Unmarshal(b, &prs); err != nil {
		return nil, nil, fmt.Errorf("parse gh pr list: %w", err)
	}
	authored, reviewed = map[string]*Tally{}, map[string]*Tally{}
	bump := func(m map[string]*Tally, login string, num int) {
		t := m[login]
		if t == nil {
			t = &Tally{Latest: fmt.Sprintf("#%d", num)}
			m[login] = t
		}
		t.N++
	}
	for _, pr := range prs {
		if a := pr.Author.Login; a != "" {
			bump(authored, a, pr.Number)
		}
		seen := map[string]bool{}
		for _, r := range pr.Reviews {
			l := r.Author.Login
			if l == "" || l == pr.Author.Login || seen[l] {
				continue
			}
			seen[l] = true
			bump(reviewed, l, pr.Number)
		}
	}
	return authored, reviewed, nil
}

// Runner 执行外部命令；测试里换成假的。
type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

// ExecRunner 是真实执行；stderr 并进错误信息，便于定位（gh 未登录、仓不存在）。
func ExecRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.Output()
	if ee, ok := err.(*exec.ExitError); ok {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(ee.Stderr)))
	}
	return out, err
}

// CollectOptions 控制采集范围。
type CollectOptions struct {
	RepoDirs map[string]string // repo id → 本地目录（YAML 没写 dir 时从 config.json 补）
	Since    string            // git log --since，默认 1 year ago
	PRLimit  int               // 每仓最多看多少个 PR，默认 200
	Feishu   bool              // 是否用 feishu-gw 查 open_id
	Run      Runner
}

// Report 是采集的旁路输出：对不上人的身份（用来补 YAML 别名）与各步失败。
type Report struct {
	Unmatched map[string]int // 身份 → 次数
	Problems  []string
	Feishu    map[string]string // person id → open_id（唯一命中才收）
}

// Collect 跑 git / gh / 飞书采集，返回边（来源 people-collect）。单仓失败只记进 Report，不中断其它仓。
func Collect(ctx context.Context, f *File, o CollectOptions) ([]store.Edge, *Report) {
	if o.Since == "" {
		o.Since = "1 year ago"
	}
	if o.PRLimit <= 0 {
		o.PRLimit = 200
	}
	if o.Run == nil {
		o.Run = ExecRunner
	}
	m := NewMatcher(f)
	for _, ig := range f.Ignore {
		m[AliasKey(ig)] = ignored
	}
	rep := &Report{Unmatched: map[string]int{}, Feishu: map[string]string{}}
	var edges []store.Edge
	for _, r := range f.Repos {
		dir := r.Dir
		if dir == "" {
			dir = o.RepoDirs[r.ID]
		}
		if dir != "" {
			out, err := o.Run(ctx, "git", "-C", dir, "log", "--since="+o.Since, "--format=%an%x09%ae%x09%as")
			if err != nil {
				rep.Problems = append(rep.Problems, fmt.Sprintf("git %s: %v", r.ID, err))
			} else {
				edges = append(edges, toEdges(m, rep, ParseGitLog(string(out)), PRepo+r.ID, "COMMITS", "近一年 %d 次提交，最近 %s")...)
			}
		}
		if r.GitHub != "" {
			out, err := o.Run(ctx, "gh", "pr", "list", "-R", r.GitHub, "--state", "all", "--limit", fmt.Sprint(o.PRLimit), "--json", "number,author,reviews")
			if err != nil {
				rep.Problems = append(rep.Problems, fmt.Sprintf("gh %s: %v", r.GitHub, err))
				continue
			}
			a, rv, err := ParsePRs(out)
			if err != nil {
				rep.Problems = append(rep.Problems, fmt.Sprintf("gh %s: %v", r.GitHub, err))
				continue
			}
			window := fmt.Sprintf("（最近 %d 个 PR 内）", o.PRLimit)
			edges = append(edges, toEdges(m, rep, a, PRepo+r.ID, "AUTHORED_PR", "发起 %d 个 PR，最近 %s"+window)...)
			edges = append(edges, toEdges(m, rep, rv, PRepo+r.ID, "REVIEWS", "评审 %d 个 PR，最近 %s"+window)...)
		}
	}
	hasFeishuTool := false
	for _, t := range f.Tools {
		hasFeishuTool = hasFeishuTool || t.ID == "feishu"
	}
	if o.Feishu && !hasFeishuTool {
		rep.Problems = append(rep.Problems, "YAML 里没有 id 为 feishu 的工具，open_id 边会悬空；已跳过飞书采集")
	}
	if o.Feishu && hasFeishuTool {
		for _, p := range f.People {
			// 只按中文姓名查：英文名 / 登录名不是飞书显示名，且 feishu-gw 对带空格的参数会解析错
			if p.FeishuID != "" || !hasCJK(p.Name) {
				continue
			}
			id, err := feishuOpenID(ctx, o.Run, p.Name)
			if err != nil {
				rep.Problems = append(rep.Problems, fmt.Sprintf("飞书 %s: %v", p.Name, err))
				continue
			}
			rep.Feishu[p.ID] = id
			edges = append(edges, store.Edge{Src: PPerson + p.ID, Dst: PTool + "feishu", Kind: "IDENTITY", Evidence: "open_id=" + id + "（按姓名搜索唯一命中，采集于 " + time.Now().Format("2006-01-02") + "）"})
		}
	}
	return edges, rep
}

// feishuOpenID 只接受唯一命中；重名或查不到都报错，避免把消息发错人。
func feishuOpenID(ctx context.Context, run Runner, name string) (string, error) {
	out, err := run(ctx, "feishu-gw", "user", "search", "--query="+name)
	if err != nil {
		return "", err
	}
	var res struct {
		Count int `json:"count"`
		Users []struct {
			OpenID string `json:"open_id"`
		} `json:"users"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return "", fmt.Errorf("parse feishu-gw: %w", err)
	}
	if len(res.Users) != 1 || res.Users[0].OpenID == "" {
		return "", fmt.Errorf("命中 %d 人（须唯一命中），需在 YAML 手填 feishu_open_id", len(res.Users))
	}
	return res.Users[0].OpenID, nil
}

func hasCJK(s string) bool {
	for _, r := range s {
		if r >= 0x4e00 && r <= 0x9fff {
			return true
		}
	}
	return false
}

// toEdges 把计数表合并到人：同一人多个身份（中文名 + 英文名提交）加总，最近证据取字典序最大的日期或首见的 PR 号。
func toEdges(m Matcher, rep *Report, tallies map[string]*Tally, dst, kind, format string) []store.Edge {
	byPerson := map[string]*Tally{}
	for ident, t := range tallies {
		pid := ""
		for _, part := range strings.Split(ident, "\t") {
			if pid = m.Match(part); pid != "" {
				break
			}
		}
		if pid == ignored || isBot(ident) {
			continue
		}
		if pid == "" {
			rep.Unmatched[strings.ReplaceAll(ident, "\t", " <")+suffix(ident)] += t.N
			continue
		}
		agg := byPerson[pid]
		if agg == nil {
			agg = &Tally{Latest: t.Latest}
			byPerson[pid] = agg
		}
		agg.N += t.N
		if newer(t.Latest, agg.Latest) {
			agg.Latest = t.Latest
		}
	}
	ids := make([]string, 0, len(byPerson))
	for id := range byPerson {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []store.Edge
	for _, id := range ids {
		t := byPerson[id]
		out = append(out, store.Edge{Src: PPerson + id, Dst: dst, Kind: kind, Evidence: fmt.Sprintf(format, t.N, t.Latest)})
	}
	return out
}

// ignored 是 Matcher 里「明确不当人看」的占位 id（YAML 的 ignore 名单）。
const ignored = "\x00ignored"

// isBot 认 GitHub App（gh 给的登录名带 app/ 前缀）与 git 作者名的 [bot] 后缀。
func isBot(ident string) bool {
	name := strings.SplitN(ident, "\t", 2)[0]
	return strings.HasPrefix(name, "app/") || strings.HasSuffix(name, "[bot]")
}

func suffix(ident string) string {
	if strings.Contains(ident, "\t") {
		return ">"
	}
	return ""
}

// newer 比较两条「最近」证据：日期按字典序；PR 号按数值。
func newer(a, b string) bool {
	if strings.HasPrefix(a, "#") && strings.HasPrefix(b, "#") {
		var x, y int
		fmt.Sscanf(a, "#%d", &x)
		fmt.Sscanf(b, "#%d", &y)
		return x > y
	}
	return a > b
}
