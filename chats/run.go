package chats

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kaitao94/work-kg/people"
	"github.com/kaitao94/work-kg/sessions"
	"github.com/kaitao94/work-kg/store"
)

// Store 是图库写入口（store.Store 满足），测试里换成假的。
type Store interface {
	Replace(repo string, nodes []store.Node, edges []store.Edge) error
}

// Runner 串起一天的流程：拉飞书 + 读收件箱 → 精简稿 → 抽取（带缓存）→ 入图 → 日报 → 归档收件箱。
type Runner struct {
	People      *people.File
	Feishu      Feishu    // nil = 不读飞书
	Extractor   Extractor // Dry 时可为 nil
	PRs         PRLookup  // nil = 不查 PR 状态
	Store       Store
	Loc         *time.Location
	InboxDir    string
	ReportDir   string
	TopicsDir   string
	CachePath   string
	Concurrency int
	Dry         bool
	Out         io.Writer

	Usage sessions.Usage // 本次运行累计（跨天）

	mu      sync.Mutex
	cache   *Cache
	metas   []ChatMeta // 会话列表一次运行只拉一次
	prCache map[string]PRStatus
}

// DayResult 是一天的处理结果。
type DayResult struct {
	Date        string
	FeishuConvs int
	FeishuMsgs  int
	InboxFiles  int
	Extracted   int // 实际调模型的会话数
	Cached      int
	ByKind      map[string]int
	Failed      int // 拉取或抽取失败的会话数；>0 时不推进状态
	GaveUp      int // 连续失败到上限、本次直接跳过的会话数（不计入 Failed，不挡状态推进）
	ReportPath  string
	Notes       []string
}

func (r *Runner) out() io.Writer {
	if r.Out == nil {
		return io.Discard
	}
	return r.Out
}

func (r *Runner) loc() *time.Location {
	if r.Loc == nil {
		r.Loc = Location()
	}
	return r.Loc
}

// RunDay 处理一天。返回 error 只表示整天无法继续（列会话失败、写库失败）；单会话失败计入 Failed。
func (r *Runner) RunDay(ctx context.Context, date string) (*DayResult, error) {
	start, end, err := DayWindow(date, r.loc())
	if err != nil {
		return nil, err
	}
	res := &DayResult{Date: date, ByKind: map[string]int{}}
	if r.cache == nil {
		if r.CachePath != "" {
			r.cache = LoadCache(r.CachePath)
		} else {
			r.cache = NewCache()
		}
	}

	convs, err := r.fetchFeishu(ctx, date, start, end, res)
	if err != nil {
		return nil, err
	}
	res.FeishuConvs = len(convs)
	for _, c := range convs {
		res.FeishuMsgs += len(c.Msgs)
	}
	inbox, images, err := r.readInbox(date, res)
	if err != nil {
		return nil, err
	}
	res.InboxFiles = len(inbox)
	all := append(convs, inbox...)

	if r.Dry {
		for _, c := range all {
			if c.Raw != "" {
				fmt.Fprintf(r.out(), "  [%s] %s 字=%d\n", c.Kind, c.Name, len([]rune(c.Raw)))
			} else {
				fmt.Fprintf(r.out(), "  [%s] %s 消息=%d\n", c.Kind, c.Name, len(c.Msgs))
			}
		}
		for _, img := range images {
			fmt.Fprintf(r.out(), "  [截图] %s（不 OCR，日报里列为待人工转文字）\n", filepath.Base(img.Show))
		}
		return res, nil
	}

	// 抽取：每个「会话 × 日」一次调用，内容哈希命中缓存就不调
	resolver := NewResolver(r.People)
	me := MeDescription(r.People)
	itemsOf := make([][]Item, len(all))
	ok := make([]bool, len(all))
	perr := r.parallel(len(all), func(i int) {
		c := all[i]
		key := CacheKey(r.Extractor.ModelName(), me, Transcript(c))
		r.mu.Lock()
		cached, hit := r.cache.Items[key]
		if hit {
			itemsOf[i], ok[i] = cached, true
			res.Cached++
			r.clearFailLocked(date, c.Key, res)
		}
		r.mu.Unlock()
		if hit {
			return
		}
		var u sessions.Usage
		items, err := r.Extractor.Extract(ctx, Transcript(c), &u)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.Usage.Calls += u.Calls
		r.Usage.Input += u.Input
		r.Usage.Output += u.Output
		if err != nil {
			n := r.recordFailLocked(date, c.Key, res)
			res.Notes = append(res.Notes, fmt.Sprintf("抽取失败「%s」：%v（第 %d 次，连续 %d 次后不再重试）", c.Name, err, n, MaxConvFailures))
			return
		}
		if items == nil {
			items = []Item{} // 空结果也缓存，避免反复为闲聊群花钱
		}
		res.Extracted++
		r.cache.Items[key] = items
		delete(r.cache.Fails, FailKey(date, c.Key))
		r.saveCacheLocked(res)
		itemsOf[i], ok[i] = items, true
	})
	if perr != nil {
		return nil, perr
	}

	var entries []Entry
	for i, c := range all {
		if ok[i] {
			entries = append(entries, resolver.Resolve(c, itemsOf[i])...)
		}
	}
	topics := r.topics(res)
	for i := range entries {
		e := &entries[i]
		res.ByKind[e.Kind]++
		for j := range e.PRs {
			e.PRs[j] = r.prStatus(ctx, e.PRs[j])
		}
		e.Work = WorkLine(e.PRs, MatchTopics(e.Text+" "+strings.Join(e.Refs, " "), topics))
	}

	nodes, edges := Build(date, entries)
	if err := r.Store.Replace(SourceName(date), nodes, edges); err != nil {
		return nil, fmt.Errorf("写图 %s: %w", SourceName(date), err)
	}

	// 先归档收件箱再写日报：归档失败要进日报的备注
	for i, c := range all {
		if ok[i] && c.src != "" {
			if err := archive(c); err != nil {
				res.Notes = append(res.Notes, err.Error())
			}
		}
	}
	// 截图列进日报后同样移到 done/<日期>/，日报链到归档后的位置；移动失败就链原位置
	var imagePaths []string
	for _, img := range images {
		if img.src != "" {
			if err := moveFile(img.src, img.Show); err != nil {
				res.Notes = append(res.Notes, err.Error())
				img.Show = img.src
			}
		}
		imagePaths = append(imagePaths, img.Show)
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Time < entries[j].Time })
	report := RenderReport(DayReport{
		Date: date, FeishuConvs: res.FeishuConvs, FeishuMsgs: res.FeishuMsgs, InboxFiles: res.InboxFiles,
		Entries: entries, Images: imagePaths, Notes: res.Notes,
	})
	if r.ReportDir != "" {
		if err := ensureReportDir(r.ReportDir); err != nil {
			return nil, err
		}
		res.ReportPath = filepath.Join(r.ReportDir, date+".md")
		if err := os.WriteFile(res.ReportPath, []byte(report), 0o644); err != nil {
			return nil, fmt.Errorf("写日报: %w", err)
		}
	}
	return res, nil
}

// fetchFeishu 列会话（一次运行只列一次）→ 排除 → 并发读当天消息，只留有消息的会话。
func (r *Runner) fetchFeishu(ctx context.Context, date string, start, end time.Time, res *DayResult) ([]*Conv, error) {
	if r.Feishu == nil {
		return nil, nil
	}
	if r.metas == nil {
		metas, err := r.Feishu.Conversations(ctx)
		if err != nil {
			return nil, err
		}
		r.metas = metas
	}
	var todo []ChatMeta
	excluded := map[string]int{}
	for _, m := range r.metas {
		if skip, why := Excluded(m, r.People.ChatIgnore); skip {
			excluded[why]++
			continue
		}
		if r.gaveUp(date, m.ID, m.Name, res) {
			continue
		}
		todo = append(todo, m)
	}
	got := make([]*Conv, len(todo))
	perr := r.parallel(len(todo), func(i int) {
		m := todo[i]
		msgs, dropped, err := r.Feishu.Messages(ctx, m.ID, start, end, MaxMsgsPerConv)
		r.mu.Lock()
		defer r.mu.Unlock()
		if err != nil {
			n := r.recordFailLocked(date, m.ID, res)
			res.Notes = append(res.Notes, fmt.Sprintf("读飞书会话「%s」失败：%v（第 %d 次，连续 %d 次后不再重试）", m.Name, err, n, MaxConvFailures))
			return
		}
		if len(msgs) == 0 {
			r.clearFailLocked(date, m.ID, res)
			return
		}
		kind := "飞书群"
		if m.Mode == "p2p" {
			kind = "飞书单聊"
		}
		c := &Conv{Key: m.ID, Name: m.Name, Kind: kind, Date: date, Msgs: msgs, Dropped: dropped}
		if dropped > 0 {
			res.Notes = append(res.Notes, fmt.Sprintf("「%s」当天消息超过 %d 条，只读了最近 %d 条", m.Name, MaxMsgsPerConv, MaxMsgsPerConv))
		}
		if AllBots(c) {
			res.Notes = append(res.Notes, fmt.Sprintf("「%s」当天 %d 条全是机器人消息，未抽取", m.Name, len(msgs)))
			r.clearFailLocked(date, m.ID, res)
			return
		}
		got[i] = c
	})
	if perr != nil {
		return nil, perr
	}
	var out []*Conv
	for _, c := range got {
		if c != nil {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if len(excluded) > 0 {
		var parts []string
		for _, why := range []string{"机器人单聊", "全员群", "chat_ignore"} {
			if excluded[why] > 0 {
				parts = append(parts, fmt.Sprintf("%s %d 个", why, excluded[why]))
			}
		}
		fmt.Fprintf(r.out(), "  飞书会话 %d 个，排除 %s\n", len(r.metas), strings.Join(parts, "、"))
	}
	sort.Strings(res.Notes)
	return out, nil
}

// inboxImage 是当天的一张截图。Show 是日报里链到的路径（已归档的就是 done 下的位置）；
// src 非空表示还在收件箱根目录，写完日报前要移到 Show。
type inboxImage struct {
	Show string
	src  string
}

// readInbox 读当天的收件箱文本（含已归档到 done/<日期>/ 的，重跑同一天不丢）与截图。
func (r *Runner) readInbox(date string, res *DayResult) ([]*Conv, []inboxImage, error) {
	if r.InboxDir == "" {
		return nil, nil, nil
	}
	if err := EnsureInbox(r.InboxDir); err != nil {
		return nil, nil, err
	}
	files, err := ListInbox(r.InboxDir, r.loc())
	if err != nil {
		return nil, nil, err
	}
	archived := map[string]bool{}
	for _, f := range files {
		if f.Done {
			archived[f.Date+"/"+f.Base] = true
		}
	}
	var convs []*Conv
	var images []inboxImage
	for _, f := range files {
		if !f.Done && archived[f.Date+"/"+f.Base] {
			// 重名文件永远归档不进去，-date 补也没用，只能改名
			if f.Date <= date {
				res.Notes = append(res.Notes, fmt.Sprintf("收件箱「%s」与已归档文件重名，改名后重跑", f.Base))
			}
			continue
		}
		if !f.Done && f.Date < date && !f.Image && !r.Dry {
			// 早于本次处理范围的新文本不会被自动轮到，提示用 -date 补（截图不抽取，不值得为它补一整天）
			res.Notes = append(res.Notes, fmt.Sprintf("收件箱「%s」归属 %s，早于本次处理日期，需 kg chats -date %s 单独补", f.Base, f.Date, f.Date))
		}
		if f.Date != date {
			continue
		}
		if f.Image {
			img := inboxImage{Show: f.Path}
			if !f.Done {
				img = inboxImage{Show: filepath.Join(r.InboxDir, "done", f.Date, f.Base), src: f.Path}
			}
			images = append(images, img)
			continue
		}
		key := "inbox:" + f.Base
		if r.gaveUp(date, key, f.Base, res) {
			continue
		}
		c, err := InboxConv(r.InboxDir, f)
		if err != nil {
			n := r.recordFailLocked(date, key, res)
			res.Notes = append(res.Notes, fmt.Sprintf("读收件箱「%s」失败：%v（第 %d 次，连续 %d 次后不再重试）", f.Base, err, n, MaxConvFailures))
			continue
		}
		if c.Raw == "" {
			continue
		}
		if c.Dropped > 0 {
			res.Notes = append(res.Notes, fmt.Sprintf("收件箱「%s」超过 %d 字，只读了末尾部分", f.Base, maxInboxRunes))
		}
		convs = append(convs, c)
	}
	return convs, images, nil
}

// gaveUp 判断这个「会话 × 日」是否已连续失败到上限；是就记一条备注并计入 GaveUp。
// 只在串行阶段调用（还没起 goroutine），但仍持锁，免得以后挪进并发段时出竞态。
func (r *Runner) gaveUp(date, key, name string, res *DayResult) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.cache.Fails[FailKey(date, key)]
	if n < MaxConvFailures {
		return false
	}
	res.GaveUp++
	res.Notes = append(res.Notes, fmt.Sprintf("「%s」连续失败 %d 次已跳过（不再重试；要重试就删 cache.json 里 fails 的「%s」）", name, n, FailKey(date, key)))
	return true
}

// recordFailLocked 记一次失败（调用方持 r.mu），返回累计次数。Dry 不记。
func (r *Runner) recordFailLocked(date, key string, res *DayResult) int {
	res.Failed++
	if r.Dry {
		return r.cache.Fails[FailKey(date, key)] + 1
	}
	r.cache.Fails[FailKey(date, key)]++
	r.saveCacheLocked(res)
	return r.cache.Fails[FailKey(date, key)]
}

// clearFailLocked 在会话走完全程（抽取成功 / 无需抽取）时清掉失败计数（调用方持 r.mu）。
func (r *Runner) clearFailLocked(date, key string, res *DayResult) {
	if r.Dry {
		return
	}
	if _, had := r.cache.Fails[FailKey(date, key)]; had {
		delete(r.cache.Fails, FailKey(date, key))
		r.saveCacheLocked(res)
	}
}

// saveCacheLocked 落盘缓存（调用方持 r.mu）；失败进备注不中断。
func (r *Runner) saveCacheLocked(res *DayResult) {
	if r.CachePath == "" || r.Dry {
		return
	}
	if err := r.cache.Save(r.CachePath); err != nil {
		res.Notes = append(res.Notes, "写抽取缓存失败："+err.Error())
	}
}

func (r *Runner) topics(res *DayResult) []Topic {
	if r.TopicsDir == "" {
		return nil
	}
	ts, err := LoadTopics(r.TopicsDir, r.ReportDir)
	if err != nil {
		res.Notes = append(res.Notes, err.Error())
	}
	return ts
}

// prStatus 查 PR 状态（一次运行内按 仓#号 缓存）；没定位到仓的不查。
func (r *Runner) prStatus(ctx context.Context, p PRStatus) PRStatus {
	if p.Repo == "" || r.PRs == nil {
		return p
	}
	k := fmt.Sprintf("%s#%d", p.Repo, p.Num)
	if r.prCache == nil {
		r.prCache = map[string]PRStatus{}
	}
	if v, ok := r.prCache[k]; ok {
		return v
	}
	state, title, err := r.PRs.PR(ctx, p.Repo, p.Num)
	if err != nil {
		p.Err = err.Error()
	} else {
		p.State, p.Title = state, title
	}
	r.prCache[k] = p
	return p
}

// parallel 以 Concurrency（默认 4）并发跑 f；任一 goroutine panic 转成错误返回，不带崩整个进程。
func (r *Runner) parallel(n int, f func(i int)) error {
	c := r.Concurrency
	if c <= 0 {
		c = 4
	}
	sem := make(chan struct{}, c)
	var wg sync.WaitGroup
	var pmu sync.Mutex
	var panics []string
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if p := recover(); p != nil {
					pmu.Lock()
					panics = append(panics, fmt.Sprint(p))
					pmu.Unlock()
				}
			}()
			f(i)
		}(i)
	}
	wg.Wait()
	if len(panics) > 0 {
		return fmt.Errorf("并发任务 panic %d 次：%s", len(panics), panics[0])
	}
	return nil
}

func ensureReportDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("建日报目录: %w", err)
	}
	readme := filepath.Join(dir, "README.md")
	if _, err := os.Stat(readme); os.IsNotExist(err) {
		return os.WriteFile(readme, []byte("# 每日聊天\n\n`work-kg/bin/kg chats` 每个工作日自动生成的聊天日报（飞书自动拉取 + 微信 / 钉钉收件箱），按日期一个文件；只含抽取条目，不含聊天原文。\n"), 0o644)
	}
	return nil
}
