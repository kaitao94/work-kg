package today

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/kaitao94/work-kg/people"
)

// ---------- 跨来源合并 ----------
//
// 同一件事常从几个来源同时冒出来：方瑶在群里说「console#779 给了评审意见」（聊天·等我回复），
// pr-board 同时报「console#779 有新反馈」（PR），台账里也可能记了一行。不合并的话清单里同一件事出现三次。
// 判同一件事的依据只用两种「身份」：同一个 PR（owner/repo#N，短写按 people.yaml repos 归一），或同一条聊天消息（openChatId + position）。
// 有共同身份的候选（传递闭包）合成一条，保留在优先级最高的那节，其余来源列进 Also。

// RepoResolver 把 PR 引用里的仓名归一成小写 owner/name；认不出的退回小写原名（两边写法一致时仍能对上）。
type RepoResolver struct {
	alias map[string]string // 小写别名 → 小写 owner/name
	names []string          // 已知仓名（小写，不含 owner），给短写做唯一后缀匹配
	full  map[string]string // 小写仓名 → 小写 owner/name
}

// NewRepoResolver 用 people.yaml 的 repos，加上运行时见到的完整仓名（PR 看板、昨日合并）建索引。
func NewRepoResolver(repos []people.Repo, extraFull []string) *RepoResolver {
	r := &RepoResolver{alias: map[string]string{}, full: map[string]string{}}
	addFull := func(full string) string {
		full = strings.ToLower(strings.TrimSpace(full))
		if full == "" || !strings.Contains(full, "/") {
			return ""
		}
		name := full[strings.LastIndexByte(full, '/')+1:]
		if _, ok := r.full[name]; !ok {
			r.full[name] = full
			r.names = append(r.names, name)
		}
		r.alias[full] = full
		r.alias[name] = full
		return full
	}
	for _, rp := range repos {
		full := addFull(rp.GitHub)
		if full == "" {
			continue
		}
		if rp.ID != "" {
			r.alias[strings.ToLower(rp.ID)] = full
		}
		if rp.Dir != "" {
			d := strings.TrimRight(rp.Dir, "/")
			r.alias[strings.ToLower(d[strings.LastIndexByte(d, '/')+1:])] = full
		}
	}
	for _, f := range extraFull {
		addFull(f)
	}
	sort.Strings(r.names)
	return r
}

// Canon 归一一个仓名：owner/name、name、people.yaml id、目录名、唯一后缀短写（「5.0-web」→ myvitals5.0-web）。
func (r *RepoResolver) Canon(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	if r == nil {
		return s
	}
	if full, ok := r.alias[s]; ok {
		return full
	}
	name := s
	if i := strings.LastIndexByte(s, '/'); i >= 0 {
		name = s[i+1:]
		if full, ok := r.alias[name]; ok {
			return full
		}
	}
	if len(name) >= 4 { // 太短的（web、app）后缀匹配容易错，宁可不归一
		hit := ""
		for _, n := range r.names {
			if strings.HasSuffix(n, name) {
				if hit != "" {
					hit = "" // 不唯一就不猜
					break
				}
				hit = n
			}
		}
		if hit != "" {
			return r.full[hit]
		}
	}
	return s
}

var (
	rePRText = regexp.MustCompile(`([A-Za-z0-9][A-Za-z0-9_.\-]*(?:/[A-Za-z0-9_.\-]+)?)#(\d+)`)
	rePRURL  = regexp.MustCompile(`github\.com/([^/\s]+/[^/\s]+)/pull/(\d+)`)
)

var notRepo = map[string]bool{"pr": true, "prs": true, "mr": true, "issue": true, "issues": true}

// CanonCtx 在 Canon 认不出（短写对上多个仓）时看上下文：上下文里只出现某一个候选仓独有的词（如 vela、myvitals50），就归到它。
// 例：「Vela接口协议」台账里的 cronjob#24 → ihealth-vela-backend-cronjob（另一个候选 ihealth-myvitals50-cronjob 的独有词没出现）。
// 两个候选的独有词都出现、或都没出现，仍不猜。
func (r *RepoResolver) CanonCtx(s, ctx string) string {
	c := r.Canon(s)
	if r == nil || strings.Contains(c, "/") || len(c) < 4 || ctx == "" {
		return c
	}
	var cands []string
	for _, n := range r.names {
		if strings.HasSuffix(n, c) {
			cands = append(cands, n)
		}
	}
	if len(cands) < 2 {
		return c
	}
	tokens := func(n string) map[string]bool {
		out := map[string]bool{}
		for _, t := range strings.FieldsFunc(n, func(r rune) bool { return r == '-' || r == '_' || r == '.' }) {
			out[t] = true
		}
		return out
	}
	common := tokens(cands[0])
	for _, n := range cands[1:] {
		tn := tokens(n)
		for t := range common {
			if !tn[t] {
				delete(common, t)
			}
		}
	}
	ctx = strings.ToLower(ctx)
	hit := ""
	for _, n := range cands {
		for t := range tokens(n) {
			if common[t] || len(t) < 3 || !strings.Contains(ctx, t) {
				continue
			}
			if hit != "" && hit != n {
				return c // 两个候选都有独有词出现：不猜
			}
			hit = n
		}
	}
	if hit == "" {
		return c
	}
	return r.full[hit]
}

// PRRefs 抽一段文字 / 链接里的 PR 身份（owner/name#N，小写）。只写「#305」不带仓名的认不出是哪个仓，不算。
func PRRefs(s string, r *RepoResolver) []string { return PRRefsCtx(s, "", r) }

// PRRefsCtx 同 PRRefs，短写仓名不唯一时用 ctx 消歧（见 CanonCtx）。
func PRRefsCtx(s, ctx string, r *RepoResolver) []string {
	var out []string
	seen := map[string]bool{}
	add := func(repo, num string) {
		k := r.CanonCtx(repo, ctx) + "#" + num
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for _, m := range rePRURL.FindAllStringSubmatch(s, -1) {
		add(m[1], m[2])
	}
	for _, m := range rePRText.FindAllStringSubmatch(rePRURL.ReplaceAllString(s, ""), -1) {
		if notRepo[strings.ToLower(m[1])] {
			continue // 「PR#305」「issue#3」：没写仓名
		}
		add(m[1], m[2])
	}
	return out
}

// ChatRef 是飞书原消息链接的身份：openChatId + position；不是飞书消息链接返回空。
func ChatRef(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	q := u.Query()
	id, pos := q.Get("openChatId"), q.Get("position")
	if id == "" || pos == "" {
		return ""
	}
	return "msg:" + id + ":" + pos
}

// IdentityKeys 是一个候选的全部身份。
func IdentityKeys(c Candidate, r *RepoResolver) []string {
	text := c.Title + " " + c.Where
	var keys []string
	for _, l := range c.Links {
		text += " " + l.Text + " " + l.URL
		if k := ChatRef(l.URL); k != "" {
			keys = append(keys, k)
		}
	}
	for _, k := range PRRefsCtx(text, text, r) {
		keys = append(keys, "pr:"+k)
	}
	return keys
}

// sectionRank：候选会落进哪节（越小越靠前）：别人在等我 < 其余待办 < 等我拍板。
func sectionRank(c Candidate) int {
	switch {
	case c.Waiting:
		return 0
	case !c.Decision:
		return 1
	}
	return 2
}

// MergeCandidates 把指向同一件事的候选合成一条：同一条飞书消息照常合；聊天 / 台账等只提到一个 PR 的，
// 挂到唯一对应的那个 PR 看板候选上；PR 看板候选之间永不合并。主条目取最靠前那节的（同节取规则分高的，再同取先出现的）；
// 合并后：人与链接取并集、等待天数取最大、「可能已处理」只在每个来源都像已处理时保留（PR 还有新反馈就不算处理完），
// 其余来源写进 Also / Sources。输出保持主条目在原列表里的先后。
func MergeCandidates(cs []Candidate, r *RepoResolver) []Candidate {
	parent := make([]int, len(cs))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	// hasPR[root]：这一组里已经有 PR 看板来源的候选。两组都有就不合——PR 看板的候选之间永不合并，
	// 任何桥接（同一条消息、同一 PR）都不许把两个 PR 拉进一组。
	hasPR := make([]bool, len(cs))
	keys := make([][]string, len(cs))
	for i, c := range cs {
		hasPR[i] = c.Source == SrcPR
		keys[i] = IdentityKeys(c, r)
	}
	union := func(i, j int) {
		ri, rj := find(i), find(j)
		if ri == rj || (hasPR[ri] && hasPR[rj]) {
			return
		}
		parent[ri] = rj
		hasPR[rj] = hasPR[rj] || hasPR[ri]
	}
	// ① 同一条飞书消息（msg:）：照常合
	owner := map[string]int{}
	for i := range cs {
		for _, k := range keys[i] {
			if !strings.HasPrefix(k, "msg:") {
				continue
			}
			if j, ok := owner[k]; ok {
				union(i, j)
			} else {
				owner[k] = i
			}
		}
	}
	// ② PR 身份：只做「非 PR 来源 → 唯一对应的那个 PR 候选」的挂靠。
	// 提到多个 PR 的候选不挂（挂哪个都不对，还会把两个 PR 桥成一组）；
	// 同一个 PR 键对应多个 PR 候选时也不挂；非 PR 来源之间不靠 PR 键互相合并。
	prOwners := map[string][]int{}
	for i, c := range cs {
		if c.Source != SrcPR {
			continue
		}
		for _, k := range keys[i] {
			if strings.HasPrefix(k, "pr:") {
				prOwners[k] = append(prOwners[k], i)
			}
		}
	}
	for i, c := range cs {
		if c.Source == SrcPR {
			continue
		}
		var prs []string
		for _, k := range keys[i] {
			if strings.HasPrefix(k, "pr:") {
				prs = append(prs, k)
			}
		}
		if len(prs) != 1 {
			continue
		}
		if os := prOwners[prs[0]]; len(os) == 1 {
			union(i, os[0])
		}
	}
	groups := map[int][]int{}
	for i := range cs {
		root := find(i)
		groups[root] = append(groups[root], i)
	}
	better := func(a, b Candidate) bool {
		if ra, rb := sectionRank(a), sectionRank(b); ra != rb {
			return ra < rb
		}
		sa, _ := RuleScore(a)
		sb, _ := RuleScore(b)
		return sa > sb
	}
	type merged struct {
		pos int
		c   Candidate
	}
	var out []merged
	for _, idx := range groups {
		best := idx[0]
		for _, i := range idx[1:] {
			if better(cs[i], cs[best]) {
				best = i
			}
		}
		m := cs[best]
		if len(idx) > 1 {
			m = absorb(cs, best, idx)
		}
		out = append(out, merged{pos: best, c: m})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].pos < out[j].pos })
	res := make([]Candidate, len(out))
	for i, m := range out {
		res[i] = m.c
	}
	return res
}

func absorb(cs []Candidate, best int, idx []int) Candidate {
	m := cs[best]
	m.Who = append([]string(nil), m.Who...)
	m.Links = append([]Link(nil), m.Links...)
	m.Sources = []string{m.Source}
	m.Parts = make([]Candidate, 0, len(idx))
	for _, i := range idx {
		m.Parts = append(m.Parts, cs[i].PartsOrSelf()...)
	}
	seenWho := map[string]bool{}
	for _, w := range m.Who {
		seenWho[w] = true
	}
	seenLink := map[string]bool{}
	for _, l := range m.Links {
		seenLink[l.URL] = true
	}
	allFollowed := m.FollowUp != ""
	for _, i := range idx {
		if i == best {
			continue
		}
		o := cs[i]
		m.Also = append(m.Also, fmt.Sprintf("%s：%s", o.Source, Trunc(o.Title, 40)))
		if !containsStr(m.Sources, o.Source) {
			m.Sources = append(m.Sources, o.Source)
		}
		for _, w := range o.Who {
			if !seenWho[w] {
				seenWho[w] = true
				m.Who = append(m.Who, w)
			}
		}
		for _, l := range o.Links {
			if l.URL != "" && !seenLink[l.URL] {
				seenLink[l.URL] = true
				m.Links = append(m.Links, l)
			}
		}
		if o.Days > m.Days {
			m.Days, m.Since = o.Days, o.Since
		}
		if o.FollowUp == "" {
			allFollowed = false
		}
	}
	if !allFollowed {
		m.FollowUp = ""
	}
	sort.Strings(m.Also)
	return m
}

func containsStr(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
