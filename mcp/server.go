// Package mcp 是一个最小的 MCP stdio 服务（JSON-RPC 2.0，按行分隔），把 query 层暴露成工具。
// 只实现 initialize / tools/list / tools/call / ping，够 Claude Code 用；不引第三方 SDK。
package mcp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"

	"github.com/kaitao94/work-kg/query"
)

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	run         func(q query.Q, a args) (string, error)
}

type args struct {
	Query string `json:"query"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	Kind  string `json:"kind"`
	Repo  string `json:"repo"`
	Limit int    `json:"limit"`
	Depth int    `json:"depth"`
}

func schema(required []string, props map[string]string) map[string]any {
	p := map[string]any{}
	for k, desc := range props {
		typ := "string"
		if k == "limit" || k == "depth" {
			typ = "integer"
		}
		p[k] = map[string]any{"type": typ, "description": desc}
	}
	if required == nil {
		required = []string{} // 序列化成 [] 而不是 null，部分 MCP 客户端不收 null
	}
	return map[string]any{"type": "object", "properties": p, "required": required}
}

const nameDesc = "符号名或完整节点 ID，如 ReminderHandler.Create、go:<包>.<类型>.<方法>、route:v5-cronjob:/api/v1/reminders/create"

var tools = []tool{
	{Name: "kg_search", Description: "在工作知识图谱里全文检索：Go 代码符号、路由、表、仓外文档（留档 / 记忆 / 下载文件）、Claude 会话里抽出的决策 / 结论 / 待办、每日工作聊天（飞书 / 微信 / 钉钉）抽出的待办 / 决策 / 等我回复（来源 chats-YYYY-MM-DD）。查业务话题、找历史决定时先用它。",
		InputSchema: schema([]string{"query"}, map[string]string{
			"query": "关键词，空格分隔多个词取交集；每词 ≥3 字节（中文 1 字即 3 字节）",
			"kind":  "限定节点类型：func method struct interface route table doc session decision conclusion todo chatitem（每日聊天条目）",
			"repo":  "按来源前缀限定，如 v5-ai-chat、nova-、dev-notes、sess:（只查会话）",
			"limit": "最多返回几条，默认 20"}),
		run: func(q query.Q, a args) (string, error) { return q.Search(a.Query, a.Kind, a.Repo, a.Limit) }},
	{Name: "kg_node", Description: "看一个节点的详情和全部直接关系（调用、实现、路由、表、提到它的文档）。",
		InputSchema: schema([]string{"name"}, map[string]string{"name": nameDesc}),
		run:         func(q query.Q, a args) (string, error) { return q.Node(a.Name) }},
	{Name: "kg_callers", Description: "谁调用了它：直接调用、经接口调用（Go 类型系统精确解析）、路由入口、跨服务 HTTP 调用方。比 grep 准，不会把同名方法混在一起。",
		InputSchema: schema([]string{"name"}, map[string]string{"name": nameDesc}),
		run:         func(q query.Q, a args) (string, error) { return q.Callers(a.Name) }},
	{Name: "kg_callees", Description: "它调用了谁、读写哪些表、发起哪些 HTTP 调用。",
		InputSchema: schema([]string{"name"}, map[string]string{"name": nameDesc}),
		run:         func(q query.Q, a args) (string, error) { return q.Callees(a.Name) }},
	{Name: "kg_route", Description: "按接口路径片段查路由：完整前缀、处理函数、哪些服务的哪个 client 函数在调它。",
		InputSchema: schema([]string{"path"}, map[string]string{"path": "路径片段，如 /reminders/create 或 beta/open"}),
		run:         func(q query.Q, a args) (string, error) { return q.Route(a.Path) }},
	{Name: "kg_table", Description: "一张表被哪些仓的哪些函数读写，以及哪些文档、会话决策提到它。改表结构 / 改口径前用。",
		InputSchema: schema([]string{"name"}, map[string]string{"name": "表名，如 ai_chat_user_version_state"}),
		run:         func(q query.Q, a args) (string, error) { return q.Table(a.Name) }},
	{Name: "kg_impact", Description: "改动影响面：从一个函数 / 方法反向追调用链（含经接口、路由、跨服务），按层列出，并汇总会受影响的对外接口。",
		InputSchema: schema([]string{"name"}, map[string]string{"name": nameDesc, "depth": "追几层，默认 3，最多 6"}),
		run:         func(q query.Q, a args) (string, error) { return q.Impact(a.Name, a.Depth) }},
	{Name: "kg_docs_for", Description: "哪些文档、会话决策 / 结论 / 待办提到了这个表、路由或方法，附原文位置（会话给 jsonl 路径:行号）。",
		InputSchema: schema([]string{"name"}, map[string]string{"name": nameDesc + "，或 table:<表名>"}),
		run:         func(q query.Q, a args) (string, error) { return q.DocsFor(a.Name) }},
	{Name: "kg_who", Description: "查人：角色、汇报关系、首选沟通渠道（飞书 / 微信 / 钉钉）与飞书 open_id、所在群、负责的产品线、在哪些仓提交 / 评审（按次数）、持有的账号、涉及的流程、会话里提到他的决策。要联系某人、找 PR 评审人、问「谁负责 X」前先用。不带参数列全部人；给角色词（如 产品、测试）列候选。",
		InputSchema: schema(nil, map[string]string{"name": "姓名、别名、GitHub 登录名或角色关键词；留空列全部"}),
		run:         func(q query.Q, a args) (string, error) { return q.Who(a.Name) }},
	{Name: "kg_howto", Description: "查一件常做的事怎么办（步骤、找谁、用哪个工具 / 账号 / 环境），或一个工具 / 账号 / 环境 / 产品线 / 群 / 仓的用法与权限规则（如 AWS 账号读写边界、飞书能否自动发）。不带参数列目录。",
		InputSchema: schema(nil, map[string]string{"query": "事情或对象的关键词，空格分隔取交集，如 正式库 SQL、aws、vela 测试服；留空列目录"}),
		run:         func(q query.Q, a args) (string, error) { return q.Howto(a.Query) }},
	{Name: "kg_item", Description: "查一件跨天跟踪的事项（kg today 每天把待办候选挂到 it-0001 这样的编号上）：状态（新来的 / 等我 / 等别人 / 在做 / 已完成）、首次出现、已挂天数、关闭原因、状态历史、在各来源（聊天 / PR / 台账 / 会话 / 记忆）的全部痕迹与相关的人。问「这件事拖了多久 / 什么时候关的 / 当初从哪冒出来的」时用。",
		InputSchema: schema([]string{"query"}, map[string]string{"query": "事项编号（it-0003）或关键词（空格分隔取交集）"}),
		run:         func(q query.Q, a args) (string, error) { return q.Item(a.Query) }},
}

// Serve 读 r 写 w，直到 r 结束。日志写 stderr（stdout 只能放协议帧）。
func Serve(q query.Q, r io.Reader, w io.Writer) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	enc := json.NewEncoder(w)
	for sc.Scan() {
		var req request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			_ = enc.Encode(response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}})
			continue
		}
		if len(req.ID) == 0 { // 通知（如 notifications/initialized）不回
			continue
		}
		resp := response{JSONRPC: "2.0", ID: req.ID}
		switch req.Method {
		case "initialize":
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if p.ProtocolVersion == "" {
				p.ProtocolVersion = "2025-06-18"
			}
			resp.Result = map[string]any{
				"protocolVersion": p.ProtocolVersion,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "work-kg", "version": "0.1.0"},
			}
		case "ping":
			resp.Result = map[string]any{}
		case "tools/list":
			resp.Result = map[string]any{"tools": tools}
		case "tools/call":
			resp.Result = call(q, req.Params)
		default:
			resp.Error = &rpcError{-32601, "method not found: " + req.Method}
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return sc.Err()
}

func call(q query.Q, raw json.RawMessage) map[string]any {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	text, isErr := "", false
	if err := json.Unmarshal(raw, &p); err != nil {
		text, isErr = "bad params: "+err.Error(), true
	} else {
		text, isErr = fmt.Sprintf("unknown tool %q", p.Name), true
		for _, t := range tools {
			if t.Name != p.Name {
				continue
			}
			var a args
			if len(p.Arguments) > 0 {
				if err := json.Unmarshal(p.Arguments, &a); err != nil {
					text = "bad arguments: " + err.Error()
					break
				}
			}
			out, err := t.run(q, a)
			if err != nil {
				log.Printf("tool %s error: %v", p.Name, err)
				text = "查询出错: " + err.Error()
				break
			}
			text, isErr = out, false
			break
		}
	}
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": isErr}
}
