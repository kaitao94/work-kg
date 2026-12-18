// kg 是工作知识图谱的命令行入口。
//
//	kg index [-config 路径] [-repo 名]   按配置抽取各仓 Go 代码入图，再做跨服务连线
//	kg docs  [-config 路径] [-repo 来源名]  文档来源入图（依赖代码节点做字典，先跑 index）
//	kg sessions [-limit N] [-match 子串] [-recent-days N] [-dry]  Claude 会话抽决策/结论/待办入图（调网关，按文件大小+mtime 缓存）
//	kg people [-collect] [-feishu]       人物 / 工具 / 账号 / 流程入图（YAML 真值）；-collect 加采 git 提交与 GitHub PR，-feishu 查 open_id
//	kg chats [-date D] [-since-last] [-dry]  每日聊天（飞书 + 收件箱）抽待办 / 决策 / 等我回复入图并写日报（调网关，按内容哈希缓存）
//	kg today [-date D] [-dry]             今日工作清单：别人在等我 / 建议先做 / 其余待办 / 昨日进度 / 等我拍板 / 人员动态（排序调一次模型，按内容哈希缓存）
//	kg mcp                                MCP stdio 服务（给 Claude Code 注册用）
//	kg stats                              打印各来源节点/边数量
//	kg sql "<SELECT ...>"                 调试用只读查询
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kaitao94/work-kg/chats"
	"github.com/kaitao94/work-kg/docs"
	"github.com/kaitao94/work-kg/gocode"
	"github.com/kaitao94/work-kg/mcp"
	"github.com/kaitao94/work-kg/people"
	"github.com/kaitao94/work-kg/query"
	"github.com/kaitao94/work-kg/sessions"
	"github.com/kaitao94/work-kg/store"
	"github.com/kaitao94/work-kg/today"
)

// Config 是 ~/.config/work-kg/config.json 的结构（含本机路径，不进仓）。
type Config struct {
	DB          string        `json:"db"`
	KnownPrefix []string      `json:"known_prefix"` // 视为自家代码的 Go 包路径前缀
	Repos       []RepoConf    `json:"repos"`
	Links       []LinkConf    `json:"links"`
	Docs        []docs.Source `json:"docs"`
	ToTextPy    string        `json:"totext_py"` // tools/totext.py 绝对路径；空则按可执行文件位置推
	Sessions    SessConf      `json:"sessions"`
	PeopleFile  string        `json:"people_file"` // 人物 / 工具 / 流程真值 YAML；空 = ~/.config/work-kg/people.yaml
	Chats       ChatsConf     `json:"chats"`
	Today       TodayConf     `json:"today"`
}

// TodayConf 是每日工作清单的配置；全部可省略。
type TodayConf struct {
	ReportDir   string   `json:"report_dir"`   // 默认 <chats.topics_dir>/每日工作
	DataDir     string   `json:"data_dir"`     // 排序缓存、群成员缓存，默认 <图库目录>/today
	PRBoard     string   `json:"pr_board"`     // 默认 ~/.claude/scripts/pr-board.py
	PRCache     string   `json:"pr_cache"`     // pr-board 失败时读的缓存，默认 ~/.claude/state/pr-board.txt
	MemoryIndex string   `json:"memory_index"` // 默认 docs 里名为 memory 的来源目录下的 MEMORY.md
	LedgerGlobs []string `json:"ledger_globs"` // 默认 <topics_dir>/*/台账*.md 与 ~/Documents/ihealth/workspace/*/台账.md
}

// ChatsConf 是每日聊天的配置；全部可省略。
type ChatsConf struct {
	Inbox       string `json:"inbox"`       // 微信 / 钉钉收件箱，默认 ~/Documents/work-kg-inbox
	TopicsDir   string `json:"topics_dir"`  // 关联在途工作用的话题根目录，默认 docs 里名为 dev-notes 的来源目录
	ReportDir   string `json:"report_dir"`  // 日报目录，默认 <topics_dir>/每日聊天
	DataDir     string `json:"data_dir"`    // 状态 / 缓存目录，默认 <图库目录>/chats
	Concurrency int    `json:"concurrency"` // 并发拉取 / 抽取数，默认 4
}

// SessConf 是会话抽取的配置。
type SessConf struct {
	ProjectsDir string `json:"projects_dir"` // ~/.claude/projects
	ClaudeEnv   string `json:"claude_env"`   // 含 ANTHROPIC_BASE_URL / ANTHROPIC_AUTH_TOKEN 的 env 文件
	Model       string `json:"model"`        // 默认 claude-opus-5-5
	Cache       string `json:"cache"`        // 抽取缓存文件
	ChunkChars  int    `json:"chunk_chars"`  // 每次调用的精简稿上限，默认 80000
}

// RepoConf 描述一个要抽取的 Go 仓。
type RepoConf struct {
	Name       string            `json:"name"`
	Dir        string            `json:"dir"`
	ClientPkgs []string          `json:"client_pkgs"` // 发起跨服务调用的目录（相对仓根）
	DIGroups   map[string]string `json:"di_groups"`   // dig 分组 -> 路由前缀（ai-chat 用）
}

// LinkConf 描述一条跨服务调用规则：from 仓 client 目录里的路径字面量，补上前缀后对到 to 仓路由。
type LinkConf struct {
	From      string   `json:"from"`
	ClientPkg string   `json:"client_pkg"` // 相对 from 仓根，如 client/cronjob
	To        string   `json:"to"`
	Prefixes  []string `json:"prefixes"` // 依次尝试的前缀，如 ["/api/v1"]；console→ai-chat 是 backend/ops 两个
}

func defaultConfigPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "work-kg", "config.json")
}

func loadConfig(p string) (*Config, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", p, err)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", p, err)
	}
	if c.DB == "" {
		c.DB = store.DefaultPath()
	}
	return &c, nil
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: kg index|stats|sql")
		os.Exit(2)
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "配置文件")
	only := fs.String("repo", "", "只重建这一个仓")
	limit := fs.Int("limit", 0, "sessions: 最多处理几个会话（0 = 不限）")
	match := fs.String("match", "", "sessions: 只处理路径或首条消息含此子串的会话")
	recentDays := fs.Int("recent-days", 0, "sessions: 只处理 jsonl 修改时间在最近 N 天内的会话（Asia/Shanghai 今天 0 点往前 N 天起算；0 = 不限）")
	dry := fs.Bool("dry", false, "sessions / chats: 只统计要发多少字 / 多少消息，不调用模型、不写库")
	collect := fs.Bool("collect", false, "people: 采集 git 提交与 GitHub PR 作者 / 评审人")
	feishu := fs.Bool("feishu", false, "people: 用 feishu-gw 按姓名查 open_id（只收唯一命中）")
	date := fs.String("date", "", "chats: 处理哪一天 YYYY-MM-DD（默认昨天）；today: 生成哪一天的清单（默认今天）")
	sinceLast := fs.Bool("since-last", false, "chats: 从上次成功日期的下一天补到昨天（最多 7 天）")
	_ = fs.Parse(os.Args[2:])
	cfg, err := loadConfig(*cfgPath)
	if err != nil {
		fatal(err)
	}
	st, err := store.Open(cfg.DB)
	if err != nil {
		fatal(err)
	}
	switch os.Args[1] {
	case "index":
		err = runIndex(cfg, st, *only)
	case "docs":
		err = runDocs(cfg, st, *only)
	case "sessions":
		err = runSessions(cfg, st, *limit, *match, *recentDays, *dry)
	case "people":
		err = runPeople(cfg, st, *collect, *feishu)
	case "chats":
		err = runChats(cfg, st, *date, *sinceLast, *dry)
	case "today":
		err = runToday(cfg, st, *date, *dry)
	case "mcp":
		err = mcp.Serve(query.Q{DB: st.DB}, os.Stdin, os.Stdout)
	case "stats":
		err = runSQL(st, `SELECT repo, kind, COUNT(*) FROM nodes GROUP BY repo, kind UNION ALL SELECT repo, 'edge:'||kind, COUNT(*) FROM edges GROUP BY repo, kind ORDER BY 1, 2`)
	case "sql":
		err = runSQL(st, strings.Join(fs.Args(), " "))
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "kg:", err)
	os.Exit(1)
}

func runIndex(cfg *Config, st *store.Store, only string) error {
	for _, r := range cfg.Repos {
		if only != "" && r.Name != only {
			continue
		}
		t0 := time.Now()
		res, err := gocode.Extract(gocode.Options{Repo: r.Name, Dir: r.Dir, KnownPrefix: cfg.KnownPrefix, ClientPkgs: r.ClientPkgs, DIGroups: r.DIGroups})
		if err != nil {
			return fmt.Errorf("extract %s: %w", r.Name, err)
		}
		edges := res.Edges
		for caller, refs := range res.ClientCalls {
			for _, ref := range refs {
				edges = append(edges, store.Edge{Src: caller, Dst: "url:" + ref.Path, Kind: "HTTP_CALL", Evidence: ref.Evidence})
			}
		}
		if err := st.Replace(r.Name, res.Nodes, edges); err != nil {
			return fmt.Errorf("write %s: %w", r.Name, err)
		}
		fmt.Printf("%-16s nodes=%d edges=%d routes=%d warnings=%d %s\n", r.Name, len(res.Nodes), len(edges), len(res.Routes), len(res.Warnings), time.Since(t0).Round(time.Millisecond))
		for i, w := range res.Warnings {
			if i >= 5 {
				fmt.Printf("  ... %d more warnings\n", len(res.Warnings)-5)
				break
			}
			fmt.Println("  warn:", w)
		}
	}
	return link(cfg, st)
}

// link 按配置把 HTTP_CALL 的路径字面量补前缀后对到目标仓路由，生成 CROSS_HTTP 边。
// 连线结果单独记在来源 "links" 下，每次全量重算。
func link(cfg *Config, st *store.Store) error {
	var out []store.Edge
	for _, l := range cfg.Links {
		rows, err := st.DB.Query(`SELECT e.src, e.dst, e.evidence FROM edges e WHERE e.repo = ? AND e.kind = 'HTTP_CALL'`, l.From)
		if err != nil {
			return err
		}
		matched, total := 0, 0
		clientPrefix := l.From + "/" + strings.Trim(l.ClientPkg, "/") + "/"
		for rows.Next() {
			var src, dst, ev string
			if err := rows.Scan(&src, &dst, &ev); err != nil {
				rows.Close()
				return err
			}
			if !strings.HasPrefix(ev, clientPrefix) {
				continue
			}
			total++
			for _, pre := range l.Prefixes {
				full := strings.TrimSuffix(pre, "/") + "/" + strings.TrimPrefix(strings.TrimPrefix(dst, "url:"), "/")
				rid := "route:" + l.To + ":" + full
				var n int
				if err := st.DB.QueryRow(`SELECT COUNT(*) FROM nodes WHERE id = ?`, rid).Scan(&n); err != nil {
					rows.Close()
					return err
				}
				if n > 0 {
					matched++
					out = append(out, store.Edge{Src: src, Dst: rid, Kind: "CROSS_HTTP", Evidence: ev})
					break
				}
			}
		}
		rows.Close()
		fmt.Printf("link %s/%s -> %s%v: %d/%d path literals matched a route\n", l.From, l.ClientPkg, l.To, l.Prefixes, matched, total)
	}
	return st.Replace("links", nil, out)
}

func runDocs(cfg *Config, st *store.Store, only string) error {
	py := cfg.ToTextPy
	if py == "" {
		exe, _ := os.Executable()
		py = filepath.Join(filepath.Dir(exe), "..", "tools", "totext.py")
	}
	dict, err := docs.LoadDict(st)
	if err != nil {
		return fmt.Errorf("load dict: %w", err)
	}
	inbox := chatsInbox(cfg)
	for _, src := range cfg.Docs {
		if only != "" && src.Name != only {
			continue
		}
		src, skip := excludeInbox(src, inbox)
		if skip {
			fmt.Printf("%-14s 跳过：来源目录就是聊天收件箱 %s\n", src.Name, inbox)
			continue
		}
		t0 := time.Now()
		ds, skipped := docs.Collect(src, py)
		nodes, edges := docs.Build(src, ds, dict)
		if err := st.Replace(src.Name, nodes, edges); err != nil {
			return fmt.Errorf("write %s: %w", src.Name, err)
		}
		fmt.Printf("%-14s docs=%d mentions=%d skipped=%d %s\n", src.Name, len(nodes), len(edges), len(skipped), time.Since(t0).Round(time.Millisecond))
		for i, s := range skipped {
			if i >= 3 {
				fmt.Printf("  ... %d more skipped\n", len(skipped)-3)
				break
			}
			fmt.Println("  skip:", s)
		}
	}
	return nil
}

// 协作层的三个来源：YAML 真值、采集结果、正文里提到人的边；各自整体替换，互不覆盖。
const (
	srcPeople   = "people"
	srcCollect  = "people-collect"
	srcMentions = "people-mentions"
	srcFeishu   = "people-feishu"
)

func peopleFile(cfg *Config) string {
	if cfg.PeopleFile != "" {
		return cfg.PeopleFile
	}
	return filepath.Join(filepath.Dir(defaultConfigPath()), "people.yaml")
}

func runPeople(cfg *Config, st *store.Store, collect, feishu bool) error {
	path := peopleFile(cfg)
	f, err := people.Load(path)
	if err != nil {
		return err
	}
	nodes, edges, err := people.Build(f)
	if err != nil {
		return err
	}
	if err := st.Replace(srcPeople, nodes, edges); err != nil {
		return fmt.Errorf("write people: %w", err)
	}
	fmt.Printf("people: nodes=%d edges=%d (%s)\n", len(nodes), len(edges), path)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if feishu { // 单独一个来源：只查飞书时不冲掉 git / gh 采集结果
		g := *f
		g.Repos = nil
		fe, rep := people.Collect(ctx, &g, people.CollectOptions{Feishu: true})
		if err := st.Replace(srcFeishu, nil, fe); err != nil {
			return fmt.Errorf("write people-feishu: %w", err)
		}
		fmt.Printf("feishu: ids=%d problems=%d\n", len(rep.Feishu), len(rep.Problems))
		for _, p := range rep.Problems {
			fmt.Println("  problem:", p)
		}
	}
	if collect {
		dirs := map[string]string{}
		for _, r := range cfg.Repos {
			dirs[r.Name] = r.Dir
		}
		ce, rep := people.Collect(ctx, f, people.CollectOptions{RepoDirs: dirs})
		if err := st.Replace(srcCollect, nil, ce); err != nil {
			return fmt.Errorf("write people-collect: %w", err)
		}
		fmt.Printf("collect: edges=%d problems=%d\n", len(ce), len(rep.Problems))
		for _, p := range rep.Problems {
			fmt.Println("  problem:", p)
		}
		type kv struct {
			k string
			n int
		}
		var um []kv
		for k, n := range rep.Unmatched {
			um = append(um, kv{k, n})
		}
		sort.Slice(um, func(i, j int) bool { return um[i].n > um[j].n || (um[i].n == um[j].n && um[i].k < um[j].k) })
		if len(um) > 0 {
			fmt.Printf("对不上人的身份（%d 个，补进 YAML 的 aliases / github 后重跑）：\n", len(um))
		}
		for i, x := range um {
			if i >= 60 {
				fmt.Printf("  ... %d more\n", len(um)-60)
				break
			}
			fmt.Printf("  %5d  %s\n", x.n, x.k)
		}
	}

	me, err := people.Mentions(st.DB, f)
	if err != nil {
		return err
	}
	if err := st.Replace(srcMentions, nil, me); err != nil {
		return fmt.Errorf("write people-mentions: %w", err)
	}
	fmt.Printf("mentions: edges=%d\n", len(me))
	return nil
}

func runSQL(st *store.Store, q string) error {
	rows, err := st.DB.Query(q)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		parts := make([]string, len(cols))
		for i, v := range vals {
			parts[i] = fmt.Sprint(v)
		}
		fmt.Println(strings.Join(parts, " | "))
	}
	return rows.Err()
}

// Opus 5.5 单价（美元 / 百万 token），来源 claude-api skill shared/models.md；只用于汇报估算。
const priceIn, priceOut = 4.0, 20.0

func runSessions(cfg *Config, st *store.Store, limit int, match string, recentDays int, dry bool) error {
	sc := cfg.Sessions
	sc.ProjectsDir = sessProjectsDir(cfg)
	if sc.Model == "" {
		sc.Model = "claude-opus-5-5"
	}
	sc.Cache = sessCachePath(cfg)
	if sc.ChunkChars == 0 {
		sc.ChunkChars = 80000
	}
	files, err := sessions.Find(sc.ProjectsDir)
	if err != nil {
		return err
	}
	cutoff := recentCutoff(time.Now(), recentDays)
	var ext *sessions.Extractor
	if !dry {
		env, err := sessions.LoadEnv(sc.ClaudeEnv, "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN")
		if err != nil {
			return err
		}
		ext = sessions.NewExtractor(env["ANTHROPIC_BASE_URL"], env["ANTHROPIC_AUTH_TOKEN"], sc.Model)
	}
	dict, err := docs.LoadDict(st)
	if err != nil {
		return fmt.Errorf("load dict: %w", err)
	}
	cache := sessions.LoadCache(sc.Cache)
	var usage sessions.Usage
	done, cached, totalChars, totalChunks, totalItems, failed := 0, 0, 0, 0, 0, 0
	nFull, nTail, nSkip := 0, 0, 0
	var ex sessions.ExtractFunc
	if !dry {
		ex = func(ctx context.Context, c string) ([]sessions.Item, error) { return ext.Extract(ctx, c, &usage) }
	}
	for _, f := range files {
		if limit > 0 && done >= limit {
			break
		}
		info, err := os.Stat(f)
		if err != nil {
			continue
		}
		if !cutoff.IsZero() && info.ModTime().Before(cutoff) {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			fmt.Println("  skip:", err)
			continue
		}
		s, err := sessions.ParseBytes(f, data)
		if err != nil {
			fmt.Println("  skip:", err)
			continue
		}
		if s.ID == "" || len(s.Msgs) == 0 {
			continue
		}
		if match != "" && !strings.Contains(f, match) && !strings.Contains(s.Title(), match) {
			continue
		}
		done++
		mode := "cached"
		ce, ok := cache[f]
		if ok && ce.Size == int64(len(data)) && ce.Mtime == info.ModTime().Unix() {
			cached++
			if dry {
				continue
			}
		} else {
			// 只追加 → 只抽新增尾段（带前文上下文）；改写 / 截断 / 从没抽过 → 整段
			res, err := sessions.Update(context.Background(), s, data, int64(len(data)), info.ModTime().Unix(), ce, ok, sc.ChunkChars, ex)
			mode = res.Mode
			totalChunks += res.Chunks
			totalChars += res.Chars
			switch res.Mode {
			case sessions.ModeFull:
				nFull++
			case sessions.ModeTail:
				nTail++
			default:
				nSkip++
			}
			if dry {
				continue
			}
			if err != nil {
				fmt.Printf("  fail %s (%s, %d/%d 段): %v\n", s.ID, res.Mode, res.Calls, res.Chunks, err)
				failed++
				continue // 不写缓存、不动图里旧数据，下次重试
			}
			ce = res.Entry
			cache[f] = ce
			if err := cache.Save(sc.Cache); err != nil {
				return fmt.Errorf("save cache: %w", err)
			}
		}
		// 按会话整体重写（来源 = sess:<id>）：Items 是累计的，旧条目按下标编号，节点 id 与内容不变，尾段新条目接着编号
		nodes, edges := sessions.Build(s, ce.Items, dict.Mentions)
		if err := st.Replace(sessions.RepoName(s.ID), nodes, edges); err != nil {
			return fmt.Errorf("write session %s: %w", s.ID, err)
		}
		totalItems += len(ce.Items)
		fmt.Printf("%s items=%d mode=%s %s\n", shortID(s.ID), len(ce.Items), mode, s.Title())
	}
	if dry {
		fmt.Printf("sessions=%d unchanged=%d need_extract=%d (full=%d tail=%d) no_new_lines=%d need_chunks=%d need_chars=%d\n",
			done, cached, nFull+nTail, nFull, nTail, nSkip, totalChunks, totalChars)
		return nil
	}
	cost := float64(usage.Input)/1e6*priceIn + float64(usage.Output)/1e6*priceOut
	fmt.Printf("sessions=%d cached=%d full=%d tail=%d skip=%d failed=%d chunks=%d chars=%d items=%d calls=%d in_tok=%d out_tok=%d cost_usd=%.2f\n",
		done, cached, nFull, nTail, nSkip, failed, totalChunks, totalChars, totalItems, usage.Calls, usage.Input, usage.Output, cost)
	return nil
}

// chatsInbox 是聊天收件箱目录（微信 / 钉钉粘贴的聊天全文）：runChats 读它，runDocs 必须避开它。
func chatsInbox(cfg *Config) string {
	if cfg.Chats.Inbox != "" {
		return cfg.Chats.Inbox
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Documents", "work-kg-inbox")
}

// excludeInbox：收件箱若在文档来源目录之下，把它的相对路径追加进 Exclude，聊天全文不进 doc 节点。
// 来源目录就是收件箱时返回 skip=true。不改调用方传进来的 Exclude 切片。
func excludeInbox(src docs.Source, inbox string) (docs.Source, bool) {
	if inbox == "" || src.Dir == "" {
		return src, false
	}
	rel, err := filepath.Rel(filepath.Clean(src.Dir), filepath.Clean(inbox))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return src, false
	}
	if rel == "." {
		return src, true
	}
	src.Exclude = append(append([]string(nil), src.Exclude...), rel)
	return src, false
}

func runChats(cfg *Config, st *store.Store, date string, sinceLast, dry bool) error {
	cc := cfg.Chats
	cc.Inbox = chatsInbox(cfg)
	if cc.TopicsDir == "" {
		for _, d := range cfg.Docs {
			if d.Name == "dev-notes" {
				cc.TopicsDir = d.Dir
			}
		}
	}
	if cc.ReportDir == "" && cc.TopicsDir != "" {
		cc.ReportDir = filepath.Join(cc.TopicsDir, "每日聊天")
	}
	if cc.ReportDir == "" {
		return fmt.Errorf("config.json 里既没有 chats.report_dir，也没有名为 dev-notes 的 docs 来源，不知道日报写哪")
	}
	if cc.DataDir == "" {
		cc.DataDir = filepath.Join(filepath.Dir(cfg.DB), "chats")
	}
	statePath := filepath.Join(cc.DataDir, "state.json")
	loc := chats.Location()

	var days []string
	switch {
	case date != "":
		if _, _, err := chats.DayWindow(date, loc); err != nil {
			return err
		}
		days = []string{date}
	case sinceLast:
		s, err := chats.LoadState(statePath)
		if err != nil {
			return err
		}
		ds, skipped, err := chats.SinceLast(s.LastSuccess, time.Now(), loc, chats.MaxCatchUpDays)
		if err != nil {
			return err
		}
		if len(skipped) > 0 {
			fmt.Printf("漏跑超过 %d 天，跳过 %s ~ %s（需要时用 -date 单独补）\n", chats.MaxCatchUpDays, skipped[0], skipped[len(skipped)-1])
		}
		days = ds
	default:
		days = []string{chats.Yesterday(time.Now(), loc)}
	}
	if len(days) == 0 {
		fmt.Println("chats: 已是最新，无需补跑")
		return nil
	}

	f, err := people.Load(peopleFile(cfg))
	if err != nil {
		return err
	}
	r := &chats.Runner{
		People: f, Feishu: chats.FeishuGW{Loc: loc}, PRs: chats.GhPR{}, Store: st, Loc: loc,
		InboxDir: cc.Inbox, ReportDir: cc.ReportDir, TopicsDir: cc.TopicsDir,
		CachePath: filepath.Join(cc.DataDir, "cache.json"), Concurrency: cc.Concurrency, Dry: dry, Out: os.Stdout,
	}
	if !dry {
		model := cfg.Sessions.Model
		if model == "" {
			model = "claude-opus-5-5"
		}
		env, err := sessions.LoadEnv(cfg.Sessions.ClaudeEnv, "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN")
		if err != nil {
			return err
		}
		r.Extractor = chats.ModelExtractor{
			X:  sessions.NewExtractor(env["ANTHROPIC_BASE_URL"], env["ANTHROPIC_AUTH_TOKEN"], model),
			Me: chats.MeDescription(f),
		}
	}

	state, err := chats.LoadState(statePath)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()
	// 是否推进状态见 chats.ShouldAdvance。-since-last 超上限放弃的日子视为已放弃，从 days[0] 起算。
	today := chats.Today(time.Now(), loc)
	expect := ""
	if state.LastSuccess != "" {
		expect = chats.NextDay(state.LastSuccess)
	}
	if sinceLast {
		expect = days[0]
	}
	advance, failedDays := true, 0
	for _, d := range days {
		fmt.Printf("== %s\n", d)
		res, err := r.RunDay(ctx, d)
		if err != nil {
			fmt.Printf("  失败：%v\n", err)
			advance = false
			failedDays++
			continue
		}
		if dry {
			fmt.Printf("  飞书会话=%d 消息=%d 收件箱文件=%d\n", res.FeishuConvs, res.FeishuMsgs, res.InboxFiles)
			for _, n := range res.Notes {
				fmt.Println("  note:", n)
			}
			continue
		}
		var kinds []string
		for _, k := range []string{"waiting", "todo", "decision", "conclusion", "question"} {
			kinds = append(kinds, fmt.Sprintf("%s=%d", k, res.ByKind[k]))
		}
		fmt.Printf("  飞书会话=%d 消息=%d 收件箱文件=%d 抽取=%d 缓存命中=%d 失败=%d 条目：%s\n  日报：%s\n",
			res.FeishuConvs, res.FeishuMsgs, res.InboxFiles, res.Extracted, res.Cached, res.Failed, strings.Join(kinds, " "), res.ReportPath)
		for _, n := range res.Notes {
			fmt.Println("  note:", n)
		}
		ok, note := chats.ShouldAdvance(d, expect, today, res.Failed == 0, advance)
		if note != "" {
			fmt.Println("  " + note)
		}
		if res.Failed > 0 {
			advance = false // 有会话失败：不推进状态，下次 -since-last 重跑这天（成功的会话走缓存不再花钱）
			failedDays++
			continue
		}
		if ok {
			state.LastSuccess, expect = d, chats.NextDay(d)
			if err := chats.SaveState(statePath, state); err != nil {
				return fmt.Errorf("写状态: %w", err)
			}
		}
	}
	u := r.Usage
	cost := float64(u.Input)/1e6*priceIn + float64(u.Output)/1e6*priceOut
	fmt.Printf("chats days=%d failed_days=%d calls=%d in_tok=%d out_tok=%d cost_usd=%.2f last_success=%s\n",
		len(days), failedDays, u.Calls, u.Input, u.Output, cost, state.LastSuccess)
	if failedDays > 0 {
		return fmt.Errorf("%d 天未完整处理，见上方 note", failedDays)
	}
	return nil
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// topicsDir 是 dev-notes 话题根目录：chats.topics_dir，否则 docs 里名为 dev-notes 的来源。
func topicsDir(cfg *Config) string {
	if cfg.Chats.TopicsDir != "" {
		return cfg.Chats.TopicsDir
	}
	for _, d := range cfg.Docs {
		if d.Name == "dev-notes" {
			return d.Dir
		}
	}
	return ""
}

func runToday(cfg *Config, st *store.Store, date string, dry bool) error {
	home, _ := os.UserHomeDir()
	tc := cfg.Today
	topics := topicsDir(cfg)
	if tc.ReportDir == "" && topics != "" {
		tc.ReportDir = filepath.Join(topics, "每日工作")
	}
	if tc.ReportDir == "" && !dry {
		return fmt.Errorf("config.json 里既没有 today.report_dir，也没有名为 dev-notes 的 docs 来源，不知道清单写哪")
	}
	if tc.DataDir == "" {
		tc.DataDir = filepath.Join(filepath.Dir(cfg.DB), "today")
	}
	if tc.PRBoard == "" {
		tc.PRBoard = filepath.Join(home, ".claude", "scripts", "pr-board.py")
	}
	if tc.PRCache == "" {
		tc.PRCache = filepath.Join(home, ".claude", "state", "pr-board.txt")
	}
	if tc.MemoryIndex == "" {
		for _, d := range cfg.Docs {
			if d.Name == "memory" {
				tc.MemoryIndex = filepath.Join(d.Dir, "MEMORY.md")
			}
		}
	}
	if len(tc.LedgerGlobs) == 0 {
		if topics != "" {
			tc.LedgerGlobs = append(tc.LedgerGlobs, filepath.Join(topics, "*", "台账*.md"))
		}
		tc.LedgerGlobs = append(tc.LedgerGlobs, filepath.Join(home, "Documents", "ihealth", "workspace", "*", "台账.md"))
	}
	loc := chats.Location()
	if date == "" {
		date = chats.Today(time.Now(), loc)
	}

	f, err := people.Load(peopleFile(cfg))
	if err != nil {
		return err
	}
	// 昨日进度：people.yaml 的仓目录，缺的从 config.json repos 补；作者 = 本人的姓名、别名、GitHub 登录名
	cfgDirs := map[string]string{}
	for _, r := range cfg.Repos {
		cfgDirs[r.Name] = r.Dir
	}
	dirs := map[string]string{}
	for _, r := range f.Repos {
		d := r.Dir
		if d == "" {
			d = cfgDirs[r.ID]
		}
		if d != "" {
			dirs[r.ID] = gitRoot(d)
		}
	}
	var authors []string
	for _, p := range f.People {
		if p.ID == f.Me {
			authors = append(append(append(authors, p.Name), p.Aliases...), p.GitHub...)
		}
	}
	model := cfg.Sessions.Model
	if model == "" {
		model = "claude-opus-5-5"
	}
	r := &today.Runner{
		People:    f,
		Chats:     today.GraphChats{DB: st.DB},
		PRs:       today.BoardPRs{Script: tc.PRBoard, CachePath: tc.PRCache, Now: time.Now},
		Ledgers:   today.FileLedgers{Globs: tc.LedgerGlobs},
		Progress:  today.GitProgress{Repos: dirs, Authors: authors},
		Sessions:  today.GraphSessions{DB: st.DB, ProjectsDir: sessProjectsDir(cfg), CachePath: sessCachePath(cfg)},
		Members:   today.FeishuMembers{CachePath: filepath.Join(tc.DataDir, "members.json"), Today: date},
		RankName:  model,
		Loc:       loc,
		ReportDir: tc.ReportDir,
		Dry:       dry,
		Out:       os.Stdout,
		PriceIn:   priceIn,
		PriceOut:  priceOut,
	}
	if tc.MemoryIndex != "" {
		r.Memory = today.FileMemory{Path: tc.MemoryIndex}
	}
	// 事项：真值 items.json（-dry 只算不写），每次整体写进图（来源 items）
	r.Items = &today.ItemTracker{Path: filepath.Join(tc.DataDir, "items.json"), PRState: today.GhPRState{}, Graph: today.GraphItems{Store: st}}
	if !dry {
		env, err := sessions.LoadEnv(cfg.Sessions.ClaudeEnv, "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN")
		if err != nil {
			fmt.Printf("today: 读模型网关配置失败，只用规则排序、事项用文本相似：%v\n", err)
		} else {
			x := sessions.NewExtractor(env["ANTHROPIC_BASE_URL"], env["ANTHROPIC_AUTH_TOKEN"], model)
			r.Ranker = today.CachedRanker{
				R:    today.ModelRanker{X: x, Me: chats.MeDescription(f)},
				Path: filepath.Join(tc.DataDir, "rank-cache.json"),
			}
			r.Items.Matcher = today.ModelItemMatcher{X: x, Me: chats.MeDescription(f)}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	res, err := r.Run(ctx, date)
	if err != nil {
		return err
	}
	var secs []string
	for _, k := range []string{today.SecWaiting, today.SecTop, today.SecTodo, today.SecProgress, today.SecDecide, today.SecPeople, today.SecClosed} {
		secs = append(secs, fmt.Sprintf("%s=%d", k, res.Sections[k]))
	}
	fmt.Printf("today %s %s calls=%d in_tok=%d out_tok=%d cost_usd=%.2f\n", res.Date, strings.Join(secs, " "), r.Usage.Calls, r.Usage.Input, r.Usage.Output, res.CostUSD)
	for _, s := range res.Statuses {
		ok := "ok"
		if !s.OK {
			ok = "FAIL"
		}
		fmt.Printf("  %-6s %-4s n=%d %s\n", s.Name, ok, s.Count, s.Note)
	}
	if res.ReportPath != "" {
		fmt.Printf("  清单：%s\n  JSON：%s\n", res.ReportPath, res.JSONPath)
	}
	return nil
}

// gitRoot 把 config.json 里指向子目录的仓（如 console/backend）退回到含 .git 的目录；找不到就原样返回。
func gitRoot(dir string) string {
	for d := dir; d != "/" && d != "."; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
	}
	return dir
}

// sessProjectsDir / sessCachePath：kg sessions 与 kg today 共用的默认值（today 用缓存判断会话抽取是否覆盖当前内容）。
func sessProjectsDir(cfg *Config) string {
	if cfg.Sessions.ProjectsDir != "" {
		return cfg.Sessions.ProjectsDir
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "projects")
}

func sessCachePath(cfg *Config) string {
	if cfg.Sessions.Cache != "" {
		return cfg.Sessions.Cache
	}
	return filepath.Join(filepath.Dir(cfg.DB), "sessions-cache.json")
}

// recentCutoff 是 -recent-days 的起点：Asia/Shanghai 今天 0 点往前 days 天（与 kg today 会话窗口同口径）；days <= 0 返回零值 = 不限。
func recentCutoff(now time.Time, days int) time.Time {
	if days <= 0 {
		return time.Time{}
	}
	loc := time.FixedZone("CST", 8*3600)
	t := now.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -days)
}
