package today

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kaitao94/work-kg/people"
	"github.com/kaitao94/work-kg/sessions"
)

// 每个数据源一个接口，Runner 只依赖接口；测试里换成假实现。

// ChatSource 读 [from, to] 日期范围内的聊天抽取条目（含 MENTIONS 到人的边）。
type ChatSource interface {
	ChatItems(ctx context.Context, from, to string) ([]ChatItem, error)
}

// PRSource 读需要看的 PR（pr-board 汇总 + 请我评审）；note 说明用了缓存等情况。
type PRSource interface {
	PRs(ctx context.Context) (prs []BoardPR, note string, err error)
}

// LedgerSource 读各台账里的「待用户」行；note 说明扫了几份、跳过几份。
type LedgerSource interface {
	Ledgers(ctx context.Context, today time.Time) (lines []LedgerLine, note string, err error)
}

// MemorySource 读记忆在途里含「待」的索引行；Dir 是 MEMORY.md 所在目录（拼链接用）。
type MemorySource interface {
	Memory(ctx context.Context) (lines []MemoryLine, dir string, err error)
}

// ProgressSource 读 [start, end) 内我的提交与合并的 PR。
type ProgressSource interface {
	Progress(ctx context.Context, start, end time.Time) (*Progress, error)
}

// SessionSource 读 since 之后活跃过的会话里没被覆盖的待办；note 说明会话抽取的新鲜度。
type SessionSource interface {
	SessionTodos(ctx context.Context, since time.Time) (todos []SessionTodo, note string, err error)
}

// MembersSource 读一批飞书群的成员姓名（chat_id → 姓名）；note 说明缓存命中情况。
type MembersSource interface {
	Members(ctx context.Context, chatIDs []string) (members map[string][]string, note string, err error)
}

// ---------- 图库 ----------

// GraphChats 从图库读 chats-<日期> 来源的 chatitem 节点。
type GraphChats struct{ DB *sql.DB }

func (g GraphChats) ChatItems(ctx context.Context, from, to string) ([]ChatItem, error) {
	lo, hi := "chats-"+from, "chats-"+to
	rows, err := g.DB.QueryContext(ctx, `SELECT id, text FROM nodes WHERE kind = 'chatitem' AND repo >= ? AND repo <= ?`, lo, hi)
	if err != nil {
		return nil, err
	}
	var items []ChatItem
	idx := map[string]int{}
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			rows.Close()
			return nil, err
		}
		idx[id] = len(items)
		items = append(items, ParseChatNode(id, text))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	er, err := g.DB.QueryContext(ctx, `SELECT src, dst FROM edges WHERE kind = 'MENTIONS' AND repo >= ? AND repo <= ? AND dst LIKE 'person:%'`, lo, hi)
	if err != nil {
		return nil, err
	}
	defer er.Close()
	for er.Next() {
		var src, dst string
		if err := er.Scan(&src, &dst); err != nil {
			return nil, err
		}
		if i, ok := idx[src]; ok {
			items[i].PersonIDs = append(items[i].PersonIDs, strings.TrimPrefix(dst, people.PPerson))
		}
	}
	return items, er.Err()
}

// GraphSessions 从图库读会话待办。只取「近期活跃（jsonl 修改时间在 since 之后）且抽取覆盖到当前内容」的会话：
// 抽取后又有新内容的会话，图里的待办可能已在后文解决，不进清单；数量写进数据源状态。
type GraphSessions struct {
	DB          *sql.DB
	ProjectsDir string // ~/.claude/projects：枚举近期活跃会话
	CachePath   string // kg sessions 的抽取缓存（文件大小 + mtime 判断抽取是否覆盖当前内容）
	Max         int    // 最多返回几条，默认 10
}

// 会话抽取新鲜度
const (
	SessFresh   = "fresh"   // 抽取覆盖到当前内容
	SessNever   = "never"   // 从没抽取过（或抽了没进图）
	SessChanged = "changed" // 抽取后文件又变了
)

// SessionFreshness 判断一个会话文件的抽取是否覆盖当前内容；口径与 kg sessions 的缓存命中一致（大小 + 秒级 mtime 都相等）。
func SessionFreshness(entry sessions.CacheEntry, cached, inGraph bool, size, mtime int64) string {
	switch {
	case !cached || !inGraph:
		return SessNever
	case entry.Size != size || entry.Mtime != mtime:
		return SessChanged
	}
	return SessFresh
}

func isTmpSession(f string) bool {
	return strings.Contains(f, "-private-tmp-") || strings.Contains(f, "-private-var-") // 临时目录里起的会话是自测 / 子任务，不是工作线
}

func (g GraphSessions) SessionTodos(ctx context.Context, since time.Time) ([]SessionTodo, string, error) {
	max := g.Max
	if max <= 0 {
		max = 10
	}
	rows, err := g.DB.QueryContext(ctx, `SELECT repo, name, file FROM nodes WHERE kind = 'session'`)
	if err != nil {
		return nil, "", err
	}
	type sess struct {
		repo, title, file string
		mtime             time.Time
	}
	graph := map[string]sess{}
	for rows.Next() {
		var s sess
		if err := rows.Scan(&s.repo, &s.title, &s.file); err != nil {
			rows.Close()
			return nil, "", err
		}
		graph[s.file] = s
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	var files []string
	if g.ProjectsDir != "" {
		files, _ = filepath.Glob(filepath.Join(g.ProjectsDir, "*", "*.jsonl"))
	} else {
		for f := range graph {
			files = append(files, f)
		}
	}
	cache := sessions.LoadCache(g.CachePath)
	var active []sess
	recent, never, changed := 0, 0, 0
	for _, f := range files {
		if isTmpSession(f) {
			continue
		}
		fi, err := os.Stat(f)
		if err != nil || fi.ModTime().Before(since) {
			continue
		}
		recent++
		gs, inGraph := graph[f]
		ce, cached := cache[f]
		switch SessionFreshness(ce, cached, inGraph, fi.Size(), fi.ModTime().Unix()) {
		case SessNever:
			never++
			continue
		case SessChanged:
			changed++
			continue
		}
		gs.mtime = fi.ModTime()
		gs.title = SessionTitle(gs.title, gs.file)
		active = append(active, gs)
	}
	sort.Slice(active, func(i, j int) bool { return active[i].mtime.After(active[j].mtime) })
	var out []SessionTodo
	for _, s := range active {
		r, err := g.DB.QueryContext(ctx, `SELECT id, kind, name, text, line FROM nodes WHERE repo = ? AND kind IN ('todo','decision','conclusion')`, s.repo)
		if err != nil {
			return nil, "", err
		}
		var items []SessItem
		for r.Next() {
			var it SessItem
			if err := r.Scan(&it.ID, &it.Kind, &it.Topic, &it.Text, &it.Line); err != nil {
				r.Close()
				return nil, "", err
			}
			it.Text = strings.TrimPrefix(it.Text, it.Topic+"：")
			items = append(items, it)
		}
		r.Close()
		for _, t := range UncoveredTodos(items) {
			out = append(out, SessionTodo{Session: s.title, Topic: t.Topic, Text: t.Text, File: s.file, Line: t.Line, Active: s.mtime.Format(DateLayout), NodeID: t.ID})
		}
	}
	if len(out) > max {
		out = out[:max]
	}
	note := fmt.Sprintf("近期活跃会话 %d 个，已抽取 %d 个；%d 个活跃会话未抽取（从没抽 %d、抽取后又有新内容 %d），它们的待办不进清单",
		recent, len(active), never+changed, never, changed)
	return out, note, nil
}

// ---------- PR ----------

// BoardPRs 跑 pr-board.py 拿汇总（失败退回它的缓存文件），再用 gh 搜「请我评审」的 PR。
type BoardPRs struct {
	Script    string // ~/.claude/scripts/pr-board.py
	CachePath string // ~/.claude/state/pr-board.txt
	Run       people.Runner
	Now       func() time.Time
}

func (b BoardPRs) run() people.Runner {
	if b.Run == nil {
		return people.ExecRunner
	}
	return b.Run
}

func (b BoardPRs) PRs(ctx context.Context) ([]BoardPR, string, error) {
	var notes []string
	cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	out, err := b.run()(cctx, "python3", b.Script)
	text := string(out)
	if err != nil {
		cached, cerr := os.ReadFile(b.CachePath)
		if cerr != nil {
			return nil, "", fmt.Errorf("pr-board 失败（%v），缓存也读不到（%v）", err, cerr)
		}
		text = string(cached)
		age := "未知"
		if fi, e := os.Stat(b.CachePath); e == nil && b.Now != nil {
			age = b.Now().Sub(fi.ModTime()).Round(time.Minute).String()
		}
		notes = append(notes, fmt.Sprintf("pr-board 失败，用了 %s 前的缓存：%v", age, Trunc(err.Error(), 80)))
	}
	prs := ParsePRBoard(text)
	seen := map[string]bool{}
	for _, p := range prs {
		seen[fmt.Sprintf("%s#%d", p.Repo, p.Num)] = true
	}
	rr, err := b.run()(cctx, "gh", "search", "prs", "--review-requested=@me", "--state=open",
		"--json", "repository,number,title,author,createdAt", "--limit", "50")
	if err != nil {
		notes = append(notes, "gh 查请我评审失败："+Trunc(err.Error(), 80))
	} else {
		req, err := ParseReviewRequested(rr)
		if err != nil {
			notes = append(notes, err.Error())
		}
		for _, p := range req {
			if !seen[fmt.Sprintf("%s#%d", p.Repo, p.Num)] {
				prs = append(prs, p)
			}
		}
	}
	return prs, strings.Join(notes, "；"), nil
}

// ParseReviewRequested 解析 `gh search prs --review-requested=@me --json repository,number,title,author,createdAt`。
// 机器人（Copilot 等）发起的跳过。
func ParseReviewRequested(b []byte) ([]BoardPR, error) {
	var rs []struct {
		Number     int    `json:"number"`
		Title      string `json:"title"`
		CreatedAt  string `json:"createdAt"`
		Repository struct {
			NameWithOwner string `json:"nameWithOwner"`
		} `json:"repository"`
		Author struct {
			Login string `json:"login"`
			IsBot bool   `json:"is_bot"`
			Type  string `json:"type"`
		} `json:"author"`
	}
	if err := json.Unmarshal(b, &rs); err != nil {
		return nil, fmt.Errorf("解析 gh search prs: %w", err)
	}
	var out []BoardPR
	for _, r := range rs {
		if r.Author.IsBot || r.Author.Type == "Bot" || strings.HasPrefix(r.Author.Login, "app/") {
			continue
		}
		created := createdDay(r.CreatedAt)
		out = append(out, BoardPR{Section: "requested", Repo: r.Repository.NameWithOwner, Num: r.Number,
			Status: "请我评审", Author: r.Author.Login, Title: r.Title, Created: created})
	}
	return out, nil
}

// shanghaiTZ：上海无夏令时，固定 +8。
var shanghaiTZ = time.FixedZone("CST", 8*3600)

// createdDay 把 gh 给的 RFC3339 时间（多为 UTC，如 2026-12-17T17:30:00Z）换成上海日期；
// 直接截前 10 位会把上海 0~8 点开的 PR 算成前一天。解析不了才退回截前 10 位。
func createdDay(s string) string {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.In(shanghaiTZ).Format(DateLayout)
	}
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

// ---------- 台账 / 记忆 ----------

// FileLedgers 按 glob 扫台账。
type FileLedgers struct{ Globs []string }

func (f FileLedgers) Ledgers(_ context.Context, today time.Time) ([]LedgerLine, string, error) {
	var files []string
	for _, g := range f.Globs {
		m, err := filepath.Glob(g)
		if err != nil {
			return nil, "", fmt.Errorf("glob %s: %w", g, err)
		}
		files = append(files, m...)
	}
	sort.Strings(files)
	var out []LedgerLine
	stale, bad := 0, 0
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			bad++
			continue
		}
		ls, st := ParseLedger(p, string(b), today)
		if st {
			stale++
		}
		out = append(out, ls...)
	}
	note := fmt.Sprintf("扫了 %d 份台账，%d 份超过 %d 天没更新已跳过", len(files), stale, LedgerStaleDays)
	if bad > 0 {
		note += fmt.Sprintf("，%d 份读不了", bad)
	}
	return out, note, nil
}

// FileMemory 读 MEMORY.md。
type FileMemory struct{ Path string }

func (f FileMemory) Memory(context.Context) ([]MemoryLine, string, error) {
	b, err := os.ReadFile(f.Path)
	if err != nil {
		return nil, "", err
	}
	return ParseMemory(string(b)), filepath.Dir(f.Path), nil
}

// ---------- git / gh 进度 ----------

// GitProgress 在各仓 `git log --all` 取我的提交，再用 gh 搜窗口内合并的我的 PR。
type GitProgress struct {
	Repos   map[string]string // repo id → 本地目录
	Authors []string          // 我的作者名 / 邮箱 / 别名（git --author 正则，多个为「或」）
	Run     people.Runner
}

func (g GitProgress) Progress(ctx context.Context, start, end time.Time) (*Progress, error) {
	run := g.Run
	if run == nil {
		run = people.ExecRunner
	}
	p := &Progress{}
	ids := make([]string, 0, len(g.Repos))
	for id := range g.Repos {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	since, until := start.Format(time.RFC3339), end.Format(time.RFC3339)
	for _, id := range ids {
		dir := g.Repos[id]
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			p.Problems = append(p.Problems, id+" 本地目录不存在")
			continue
		}
		args := []string{"-C", dir, "log", "--no-merges", "--exclude=refs/stash", "--all", "--since=" + since, "--until=" + until, "--format=%h%x09%s"}
		for _, a := range g.Authors {
			args = append(args, "--author="+a)
		}
		out, err := run(ctx, "git", args...)
		if err != nil {
			p.Problems = append(p.Problems, fmt.Sprintf("git %s: %s", id, Trunc(err.Error(), 60)))
			continue
		}
		if cs := ParseCommits(string(out)); len(cs) > 0 {
			p.Repos = append(p.Repos, RepoProgress{Repo: id, Commits: cs})
		}
	}
	rng := start.UTC().Format("2006-01-02T15:04:05Z") + ".." + end.UTC().Format("2006-01-02T15:04:05Z")
	out, err := run(ctx, "gh", "search", "prs", "--author=@me", "--merged-at="+rng, "--json", "repository,number,title,url", "--limit", "100")
	if err != nil {
		p.Problems = append(p.Problems, "gh 查合并的 PR 失败："+Trunc(err.Error(), 60))
		return p, nil
	}
	var rs []struct {
		Number     int    `json:"number"`
		Title      string `json:"title"`
		URL        string `json:"url"`
		Repository struct {
			NameWithOwner string `json:"nameWithOwner"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(out, &rs); err != nil {
		p.Problems = append(p.Problems, "解析 gh 合并 PR 失败")
		return p, nil
	}
	for _, r := range rs {
		p.Merged = append(p.Merged, MergedPR{Repo: r.Repository.NameWithOwner, Num: r.Number, Title: r.Title, URL: r.URL})
	}
	sort.Slice(p.Merged, func(i, j int) bool {
		if p.Merged[i].Repo != p.Merged[j].Repo {
			return p.Merged[i].Repo < p.Merged[j].Repo
		}
		return p.Merged[i].Num < p.Merged[j].Num
	})
	return p, nil
}

// ---------- 飞书群成员 ----------

// FeishuMembers 用 feishu-gw 读群成员，按天缓存到 CachePath（同一天重跑不再请求）。
type FeishuMembers struct {
	CachePath string
	Today     string
	Run       people.Runner
}

type membersCache struct {
	Date  string              `json:"date"`
	Chats map[string][]string `json:"chats"`
}

func (f FeishuMembers) Members(ctx context.Context, chatIDs []string) (map[string][]string, string, error) {
	run := f.Run
	if run == nil {
		run = people.ExecRunner
	}
	c := membersCache{Chats: map[string][]string{}}
	if b, err := os.ReadFile(f.CachePath); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	if c.Date != f.Today || c.Chats == nil {
		c = membersCache{Date: f.Today, Chats: map[string][]string{}}
	}
	out := map[string][]string{}
	hit, fetched, failed := 0, 0, 0
	var firstErr error
	for _, id := range chatIDs {
		if ms, ok := c.Chats[id]; ok {
			out[id] = ms
			hit++
			continue
		}
		ms, err := chatMembers(ctx, run, id)
		if err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		c.Chats[id], out[id] = ms, ms
		fetched++
	}
	if fetched > 0 && f.CachePath != "" {
		if err := os.MkdirAll(filepath.Dir(f.CachePath), 0o755); err == nil {
			if b, err := json.Marshal(c); err == nil {
				_ = os.WriteFile(f.CachePath, b, 0o600)
			}
		}
	}
	note := fmt.Sprintf("%d 个群：缓存 %d、新拉 %d、失败 %d", len(chatIDs), hit, fetched, failed)
	if failed > 0 && failed == len(chatIDs) {
		return out, note, fmt.Errorf("群成员全部拉取失败：%v", firstErr)
	}
	return out, note, nil
}

const maxMemberPages = 20

func chatMembers(ctx context.Context, run people.Runner, chatID string) ([]string, error) {
	var names []string
	token := ""
	for page := 0; page < maxMemberPages; page++ {
		args := []string{"chat", "members", "list", "--chat_id=" + chatID, "--format=compact"}
		if token != "" {
			args = append(args, "--page_token="+token)
		}
		out, err := run(ctx, "feishu-gw", args...)
		if err != nil {
			return nil, err
		}
		var res struct {
			Items []struct {
				Name    string `json:"name"`
				IsAgent bool   `json:"is_agent"`
			} `json:"items"`
			HasMore   bool    `json:"has_more"`
			PageToken *string `json:"page_token"`
		}
		if err := json.Unmarshal(out, &res); err != nil {
			return nil, fmt.Errorf("解析群成员: %w", err)
		}
		for _, it := range res.Items {
			if !it.IsAgent && strings.TrimSpace(it.Name) != "" {
				names = append(names, strings.TrimSpace(it.Name))
			}
		}
		if !res.HasMore || res.PageToken == nil || *res.PageToken == "" {
			return names, nil
		}
		token = *res.PageToken
	}
	return names, fmt.Errorf("群成员超过 %d 页，已截断", maxMemberPages)
}

// SessionTitle 是会话的展示名：首条消息是协调会话注入的背景（Background… / <…>）时改用项目目录名。
func SessionTitle(title, file string) string {
	t := strings.TrimSpace(title)
	if t == "" || strings.HasPrefix(t, "Background") || strings.HasPrefix(t, "<") {
		proj := filepath.Base(filepath.Dir(file))
		if i := strings.LastIndex(proj, "-"); i >= 0 && i+1 < len(proj) {
			proj = proj[i+1:]
		}
		return "会话@" + proj
	}
	return t
}
