# work-kg

把多仓 Go 后端、仓外散落文档、Claude Code 会话记录建成一张本机知识图谱，经 MCP 给 Claude Code 查。

```
Go 仓 ──go/packages+go/types──> 函数/方法/接口/路由/表 ─┐
文档(md/pdf/docx/xlsx) ──字典匹配──> MENTIONS ──────────┼──> SQLite(FTS5) ──> kg mcp ──> Claude Code
会话 jsonl ──Claude 抽取──> 决策/结论/待办(带行号) ──────┘
```

- **代码层**：调用边按类型系统解析（同名方法按接收者区分、经接口调用、`types.Implements`），
  路由支持 gin / `helpers.RegInfo`+dig 分组前缀 / Go 1.22 `ServeMux`，跨服务调用按 client 包路径字面量 + 前缀对到目标仓路由，
  表名来自 `TableName()`、`.Table()`、SQL 字面量与常量拼接。只收生产代码（不含 `_test.go`）
- **文档层**：md/txt/sql 直读，docx/doc/rtf 走 macOS `textutil`，pdf/xlsx 走 `tools/totext.py`（pypdf/openpyxl）
- **会话层**：`~/.claude/projects/*/*.jsonl` 只取用户与助手正文，调 Claude（结构化输出）抽决策 / 结论 / 待办，按文件大小+mtime 缓存
- **数据只在本机**：图库与配置都在仓外（`~/.local/share/work-kg/`、`~/.config/work-kg/config.json`），本仓只有工具代码

## 用法

```bash
go build -o bin/kg ./cmd/kg
cp config.example.json ~/.config/work-kg/config.json   # 改成本机路径
bin/kg index      # 代码入图 + 跨服务连线
bin/kg docs       # 文档入图（依赖代码节点做字典，先跑 index）
bin/kg sessions -dry          # 先看要发多少字
bin/kg sessions -limit 20     # 会话抽取（调模型，有花费）
claude mcp add --scope user work-kg -- "$PWD/bin/kg" mcp
```

MCP 工具：`kg_search` `kg_node` `kg_callers` `kg_callees` `kg_route` `kg_table` `kg_impact` `kg_docs_for` `kg_who` `kg_howto`。

## 协作层（人 · 工具 · 账号 · 流程）

```
people.yaml（人工真值）──> person / tool / channel / account / env / product / repo / howto
                              REPORTS_TO REACH_VIA ROLE_IN MEMBER_OF OWNS ACCESS INVOLVES …
git log + gh pr list ──采集──> person -COMMITS / AUTHORED_PR / REVIEWS-> repo（带次数与最近一条）
feishu-gw user search ─────> person -IDENTITY-> tool:feishu（只收唯一命中）
文档 / 会话正文找人名 ──────> doc|decision -MENTIONS-> person
```

```bash
bin/kg people                 # YAML 入图 + 重算「被提到」（秒级）
bin/kg people -collect        # 加采 git 提交与 GitHub PR 作者 / 评审人，输出对不上人的身份供补别名
bin/kg people -feishu         # 按中文姓名查飞书 open_id
```

- YAML 默认 `~/.config/work-kg/people.yaml`（可在 config.json 设 `people_file`），未知键名、拼错的 id 引用都会报错且不入图
- 角色、汇报关系只认 YAML；采集结果在查询里标「（采集）」，三个来源（people / people-collect / people-feishu）各自整体替换
- `kg_who 名字|别名|GitHub 登录名|角色词`：联系方式、群、产品线角色、仓活动、账号、相关流程、提到他的决策
- `kg_howto 关键词`：流程步骤与涉及的人 / 工具 / 账号 / 环境；也能查单个工具或账号的权限规则

## 已知缺口

- 中间件对路由的影响不建模：改 auth 中间件里的调用，`kg_impact` 只报直接路由
- 经反射 / 函数值 / 内联 FuncLit 注册的处理函数看不到
- 会话按段抽取，段内看不到后文结论，早期待办可能已在后文解决
- 只建 Go 精确层；TS/Java/Python 交给 codebase-memory-mcp 等通用工具
