// Package people 把「人 · 沟通工具 · 账号 · 环境 · 产品 · 怎么办」这层协作知识建进图谱。
//
// 真值来自本机一份人工维护的 YAML（不进任何仓）：角色、汇报关系、首选渠道只认它。
// 采集器（git 提交、GitHub PR、飞书 open_id）只补「谁在哪个仓干活、谁评审」这类有证据的事实，
// 写在单独的来源里，查询时与 YAML 区分展示。
package people

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/kaitao94/work-kg/store"
)

// File 是 people.yaml 的结构。
type File struct {
	Me       string    `yaml:"me"` // 本人的 person id；不给本人建「被提到」边（到处都是，没有信息量）
	People   []Person  `yaml:"people"`
	Tools    []Tool    `yaml:"tools"`
	Channels []Channel `yaml:"channels"`
	Accounts []Account `yaml:"accounts"`
	Envs     []Env     `yaml:"envs"`
	Products []Product `yaml:"products"`
	Repos    []Repo    `yaml:"repos"`
	Howtos   []Howto   `yaml:"howtos"`
	Ignore   []string  `yaml:"ignore"` // 采集时不当人看的身份（测试机、构建机、AI 账号）；app/ 前缀与 [bot] 后缀已内置
	// ChatIgnore 是每日聊天抽取不读的会话，按会话名或 chat_id 精确匹配；机器人单聊与「全员群」已内置排除
	ChatIgnore []string `yaml:"chat_ignore"`
}

// Person 是一个人。Role / ReportsTo 只有用户确认过才写，Confidence 标「确认」或「推断」。
type Person struct {
	ID         string   `yaml:"id"`
	Name       string   `yaml:"name"`
	Role       string   `yaml:"role"`
	ReportsTo  string   `yaml:"reports_to"`
	Confidence string   `yaml:"confidence"` // 确认 / 推断；空 = 推断
	Aliases    []string `yaml:"aliases"`    // git 作者名、邮箱前缀、昵称；用于对上采集结果和「被提到」
	GitHub     []string `yaml:"github"`     // GitHub 登录名（可多个）
	Reach      []string `yaml:"reach"`      // 沟通工具 id，第一个 = 首选
	Products   []Role   `yaml:"products"`
	FeishuID   string   `yaml:"feishu_open_id"`
	Note       string   `yaml:"note"`
}

// Role 是某人在某产品线上的角色。
type Role struct {
	Product string `yaml:"product"`
	As      string `yaml:"as"`
}

// Tool 是一个沟通或工作工具。Access 写 Claude 能不能用、怎么用。
type Tool struct {
	ID     string `yaml:"id"`
	Name   string `yaml:"name"`
	Kind   string `yaml:"kind"`   // 沟通 / 代码 / 云 / 文档 …
	Access string `yaml:"access"` // 如「自动：feishu-gw CLI」「无接口：只能用户手动」
	How    string `yaml:"how"`
}

// Channel 是一个群或频道。
type Channel struct {
	ID      string   `yaml:"id"`
	Name    string   `yaml:"name"`
	Tool    string   `yaml:"tool"`
	Purpose string   `yaml:"purpose"`
	Members []string `yaml:"members"`
	ChatID  string   `yaml:"chat_id"`
}

// Account 是一个账号（AWS profile、GitHub 账号、飞书机器人…）及其权限规则。
type Account struct {
	ID    string   `yaml:"id"`
	Name  string   `yaml:"name"`
	Tool  string   `yaml:"tool"`
	Owner string   `yaml:"owner"`
	Ident string   `yaml:"ident"` // profile 名 / 登录名；不放密钥
	Scope string   `yaml:"scope"`
	Read  string   `yaml:"read"`  // 如「自动」
	Write string   `yaml:"write"` // 如「先与人确认」
	Envs  []string `yaml:"envs"`
	Note  string   `yaml:"note"`
}

// Env 是一个运行环境（测试服、正式服、打包机…）。
type Env struct {
	ID      string `yaml:"id"`
	Name    string `yaml:"name"`
	Product string `yaml:"product"`
	Note    string `yaml:"note"`
}

// Product 是一条产品线或一个版本。
type Product struct {
	ID     string `yaml:"id"`
	Name   string `yaml:"name"`
	Status string `yaml:"status"`
	Note   string `yaml:"note"`
}

// Repo 是一个代码仓。ID 与 config.json 的 repos[].name 一致时自动拿到本地目录。
type Repo struct {
	ID      string `yaml:"id"`
	GitHub  string `yaml:"github"` // owner/name
	Dir     string `yaml:"dir"`
	Product string `yaml:"product"`
	Note    string `yaml:"note"`
}

// Howto 是一件常做的事：步骤、找谁、用什么工具和账号。
type Howto struct {
	ID       string   `yaml:"id"`
	Name     string   `yaml:"name"`
	Steps    []string `yaml:"steps"`
	People   []string `yaml:"people"`
	Tools    []string `yaml:"tools"`
	Accounts []string `yaml:"accounts"`
	Envs     []string `yaml:"envs"`
	Channels []string `yaml:"channels"`
	Note     string   `yaml:"note"`
}

// Load 读并解析 people.yaml，未知字段报错（防拼错键名静默丢数据）。
func Load(path string) (*File, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return Parse(b)
}

// Parse 解析 YAML 文本。
func Parse(b []byte) (*File, error) {
	var f File
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("parse people yaml: %w", err)
	}
	return &f, nil
}

// 节点 ID 前缀。
const (
	PPerson  = "person:"
	PTool    = "tool:"
	PChannel = "channel:"
	PAccount = "account:"
	PEnv     = "env:"
	PProduct = "product:"
	PRepo    = "repo:"
	PHowto   = "howto:"
	PAlias   = "alias:"
)

// AliasKey 把一个称呼归一成别名边的终点（不分大小写、去空白）。
func AliasKey(s string) string {
	return PAlias + strings.ToLower(strings.Join(strings.Fields(s), ""))
}

// Build 把 YAML 转成节点与边；任何引用对不上（拼错 id）都收集成错误返回，一个都不入图。
func Build(f *File) ([]store.Node, []store.Edge, error) {
	ids := map[string]bool{}
	var errs []string
	add := func(prefix, id, what string) {
		if id == "" {
			errs = append(errs, what+" 缺 id")
			return
		}
		if ids[prefix+id] {
			errs = append(errs, "重复 id "+prefix+id)
		}
		ids[prefix+id] = true
	}
	for _, x := range f.People {
		add(PPerson, x.ID, "person "+x.Name)
	}
	for _, x := range f.Tools {
		add(PTool, x.ID, "tool "+x.Name)
	}
	for _, x := range f.Channels {
		add(PChannel, x.ID, "channel "+x.Name)
	}
	for _, x := range f.Accounts {
		add(PAccount, x.ID, "account "+x.Name)
	}
	for _, x := range f.Envs {
		add(PEnv, x.ID, "env "+x.Name)
	}
	for _, x := range f.Products {
		add(PProduct, x.ID, "product "+x.Name)
	}
	for _, x := range f.Repos {
		add(PRepo, x.ID, "repo "+x.GitHub)
	}
	for _, x := range f.Howtos {
		add(PHowto, x.ID, "howto "+x.Name)
	}
	ref := func(prefix, id, where string) string {
		if id == "" {
			return ""
		}
		if !ids[prefix+id] {
			errs = append(errs, fmt.Sprintf("%s 引用了不存在的 %s%s", where, prefix, id))
			return ""
		}
		return prefix + id
	}
	if f.Me != "" {
		ref(PPerson, f.Me, "me")
	}
	// 同一别名（含 ignore 名单）归到两个身份会让采集把提交记错人，直接报错
	owner := map[string]string{}
	claim := func(alias, who string) {
		if alias == "" {
			return
		}
		k := AliasKey(alias)
		if prev, ok := owner[k]; ok && prev != who {
			errs = append(errs, fmt.Sprintf("别名「%s」同时属于 %s 和 %s", alias, prev, who))
		}
		owner[k] = who
	}
	for _, p := range f.People {
		for _, a := range append(append([]string{p.ID, p.Name}, p.Aliases...), p.GitHub...) {
			claim(a, PPerson+p.ID)
		}
	}
	for _, ig := range f.Ignore {
		claim(ig, "ignore")
	}

	var nodes []store.Node
	var edges []store.Edge
	edge := func(src, dst, kind, ev string) {
		if dst != "" {
			edges = append(edges, store.Edge{Src: src, Dst: dst, Kind: kind, Evidence: ev})
		}
	}
	names := map[string]string{} // id → 显示名，用于拼节点正文
	for _, x := range f.People {
		names[PPerson+x.ID] = x.Name
	}
	for _, x := range f.Tools {
		names[PTool+x.ID] = x.Name
	}

	for _, p := range f.People {
		id := PPerson + p.ID
		conf := p.Confidence
		if conf == "" {
			conf = "推断"
		}
		var t []string
		t = append(t, "角色："+orDash(p.Role)+"（"+conf+"）")
		if p.ReportsTo != "" {
			t = append(t, "汇报给："+names[PPerson+p.ReportsTo])
		}
		if len(p.Reach) > 0 {
			var rs []string
			for _, r := range p.Reach {
				rs = append(rs, names[PTool+r])
			}
			t = append(t, "沟通："+strings.Join(rs, " > "))
		}
		if len(p.Aliases)+len(p.GitHub) > 0 {
			t = append(t, "别名："+strings.Join(append(append([]string{}, p.Aliases...), p.GitHub...), " / "))
		}
		if p.FeishuID != "" {
			t = append(t, "飞书 open_id："+p.FeishuID)
		}
		if p.Note != "" {
			t = append(t, "备注："+p.Note)
		}
		nodes = append(nodes, store.Node{ID: id, Kind: "person", Name: p.Name, File: "people.yaml", Text: strings.Join(t, "；")})
		edge(id, ref(PPerson, p.ReportsTo, id+".reports_to"), "REPORTS_TO", "people.yaml")
		for i, r := range p.Reach {
			ev := "备用"
			if i == 0 {
				ev = "首选"
			}
			edge(id, ref(PTool, r, id+".reach"), "REACH_VIA", ev)
		}
		// 边主键是 (src,dst,kind)：同一产品线的多个角色合成一条，否则后写的被静默丢掉
		roles, order := map[string][]string{}, []string{}
		for _, r := range p.Products {
			if _, ok := roles[r.Product]; !ok {
				order = append(order, r.Product)
			}
			roles[r.Product] = append(roles[r.Product], orDash(r.As))
		}
		for _, prod := range order {
			edge(id, ref(PProduct, prod, id+".products"), "ROLE_IN", strings.Join(roles[prod], "、"))
		}
		seen := map[string]bool{}
		for _, a := range append(append([]string{p.ID, p.Name}, p.Aliases...), p.GitHub...) {
			k := AliasKey(a)
			if a == "" || seen[k] {
				continue
			}
			seen[k] = true
			edge(id, k, "ALIAS", a)
		}
	}
	for _, x := range f.Tools {
		nodes = append(nodes, store.Node{ID: PTool + x.ID, Kind: "tool", Name: x.Name, File: "people.yaml",
			Text: join("类型："+x.Kind, "Claude 能否使用："+x.Access, x.How)})
	}
	for _, x := range f.Channels {
		id := PChannel + x.ID
		nodes = append(nodes, store.Node{ID: id, Kind: "channel", Name: x.Name, File: "people.yaml",
			Text: join("用途："+x.Purpose, ifNotEmpty("chat_id：", x.ChatID))})
		edge(id, ref(PTool, x.Tool, id+".tool"), "ON_TOOL", "people.yaml")
		for _, m := range x.Members {
			if p := ref(PPerson, m, id+".members"); p != "" {
				edge(p, id, "MEMBER_OF", "people.yaml")
			}
		}
	}
	for _, x := range f.Accounts {
		id := PAccount + x.ID
		nodes = append(nodes, store.Node{ID: id, Kind: "account", Name: x.Name, File: "people.yaml",
			Text: join("标识："+x.Ident, "范围："+x.Scope, "读："+orDash(x.Read), "写："+orDash(x.Write), x.Note)})
		edge(id, ref(PTool, x.Tool, id+".tool"), "ON_TOOL", "people.yaml")
		if o := ref(PPerson, x.Owner, id+".owner"); o != "" {
			edge(o, id, "OWNS", "people.yaml")
		}
		for _, e := range x.Envs {
			edge(id, ref(PEnv, e, id+".envs"), "ACCESS", "读："+orDash(x.Read)+"；写："+orDash(x.Write))
		}
	}
	for _, x := range f.Envs {
		id := PEnv + x.ID
		nodes = append(nodes, store.Node{ID: id, Kind: "env", Name: x.Name, File: "people.yaml", Text: x.Note})
		edge(id, ref(PProduct, x.Product, id+".product"), "ENV_OF", "people.yaml")
	}
	for _, x := range f.Products {
		nodes = append(nodes, store.Node{ID: PProduct + x.ID, Kind: "product", Name: x.Name, File: "people.yaml",
			Text: join("状态："+x.Status, x.Note)})
	}
	for _, x := range f.Repos {
		id := PRepo + x.ID
		nodes = append(nodes, store.Node{ID: id, Kind: "repo", Name: x.ID, File: x.GitHub, Text: join("GitHub："+x.GitHub, x.Note)})
		edge(id, ref(PProduct, x.Product, id+".product"), "PART_OF", "people.yaml")
	}
	for _, x := range f.Howtos {
		id := PHowto + x.ID
		var steps []string
		for i, s := range x.Steps {
			steps = append(steps, fmt.Sprintf("%d. %s", i+1, s))
		}
		nodes = append(nodes, store.Node{ID: id, Kind: "howto", Name: x.Name, File: "people.yaml",
			Text: join(strings.Join(steps, "\n"), x.Note)})
		for _, v := range x.People {
			edge(id, ref(PPerson, v, id+".people"), "INVOLVES", "people.yaml")
		}
		for _, v := range x.Tools {
			edge(id, ref(PTool, v, id+".tools"), "INVOLVES", "people.yaml")
		}
		for _, v := range x.Accounts {
			edge(id, ref(PAccount, v, id+".accounts"), "INVOLVES", "people.yaml")
		}
		for _, v := range x.Envs {
			edge(id, ref(PEnv, v, id+".envs"), "INVOLVES", "people.yaml")
		}
		for _, v := range x.Channels {
			edge(id, ref(PChannel, v, id+".channels"), "INVOLVES", "people.yaml")
		}
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return nil, nil, fmt.Errorf("people.yaml 有 %d 处问题：\n  %s", len(errs), strings.Join(errs, "\n  "))
	}
	return nodes, edges, nil
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func ifNotEmpty(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}

// join 用「；」连接非空且不只有「标签：」的片段。
func join(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p == "" || strings.HasSuffix(p, "：") {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, "；")
}
