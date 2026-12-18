# work-kg

把多仓 Go 后端、仓外散落文档、Claude Code 会话记录、每日工作聊天建成一张本机知识图谱，经 MCP 给 Claude Code 查。

```
Go 仓 ──go/packages+go/types──> 函数/方法/接口/路由/表 ─┐
文档(md/pdf/docx/xlsx) ──字典匹配──> MENTIONS ──────────┼──> SQLite(FTS5) ──> kg mcp ──> Claude Code
会话 jsonl ──Claude 抽取──> 决策/结论/待办(带行号) ──────┘
```

- **代码层**：调用边按类型系统解析（同名方法按接收者区分、经接口调用、`types.Implements`），
  路由支持 gin / `helpers.RegInfo`+dig 分组前缀 / Go 1.22 `ServeMux`，跨服务调用按 client 包路径字面量 + 前缀对到目标仓路由，
  表名来自 `TableName()`、`.Table()`、SQL 字面量与常量拼接。只收生产代码（不含 `_test.go`）
- **文档层**：md/txt/sql 直读，docx/doc/rtf 走 macOS `textutil`，pdf/xlsx 走 `tools/totext.py`（pypdf/openpyxl）
- **会话层**：`~/.claude/projects/*/*.jsonl` 只取用户与助手正文，调 Claude（结构化输出）抽决策 / 结论 / 待办，按文件大小+mtime 缓存；
  文件只追加时只抽新增尾段（带前 2000 字作上下文，新条目接在该会话已有条目后、节点序号接着排），文件变短或已抽前缀的 sha256 对不上才整段重抽
- **数据只在本机**：图库与配置都在仓外（`~/.local/share/work-kg/`、`~/.config/work-kg/config.json`），本仓只有工具代码

## 用法

```bash
go build -o bin/kg ./cmd/kg
cp config.example.json ~/.config/work-kg/config.json   # 改成本机路径
bin/kg index      # 代码入图 + 跨服务连线
bin/kg docs       # 文档入图（依赖代码节点做字典，先跑 index）
bin/kg sessions -dry          # 先看要发多少字、缓存未命中要抽几个（need_extract）
bin/kg sessions -recent-days 3 # 只处理近 3 天（Asia/Shanghai 今天 0 点往前 3 天）修改过的会话
bin/kg sessions -limit 20     # 会话抽取（调模型，有花费）
claude mcp add --scope user work-kg -- "$PWD/bin/kg" mcp
```

MCP 工具：`kg_search` `kg_node` `kg_callers` `kg_callees` `kg_route` `kg_table` `kg_impact` `kg_docs_for` `kg_who` `kg_howto` `kg_item`。

## 协作层（人 · 工具 · 账号 · 流程）

```
people.yaml（人工真值）──> person / tool / channel / account / env / product / repo / howto
                              REPORTS_TO REACH_VIA ROLE_IN MEMBER_OF OWNS ACCESS INVOLVES …
git log + gh pr list ──采集──> person -COMMITS / AUTHORED_PR / REVIEWS-> repo（带次数与最近一条）
feishu-gw user search ─────> person -IDENTITY-> tool:feishu（只收唯一命中）
文档 / 会话正文找人名 ──────> doc|decision -MENTIONS-> person
```

```bash
bin/kg people                 # YAML 入图 + 重算「被提到」（秒级）；重跑 docs / sessions 后也要跑一次
bin/kg people -collect        # 加采 git 提交与 GitHub PR 作者 / 评审人，输出对不上人的身份供补别名
bin/kg people -feishu         # 按中文姓名查飞书 open_id
```

- YAML 默认 `~/.config/work-kg/people.yaml`（可在 config.json 设 `people_file`），未知键名、拼错的 id 引用都会报错且不入图
- 角色、汇报关系只认 YAML；采集结果在查询里标「（采集）」，三个来源（people / people-collect / people-feishu）各自整体替换
- `kg_who 名字|别名|GitHub 登录名|角色词`：联系方式、群、产品线角色、仓活动、账号、相关流程、提到他的决策
- `kg_howto 关键词`：流程步骤与涉及的人 / 工具 / 账号 / 环境；也能查单个工具或账号的权限规则

## 每日聊天

```
飞书（feishu-gw，用户身份）─┐
                            ├─> 会话×日 精简稿 ──Claude 抽取（内容哈希缓存）──> 等我回复 / 待办 / 决策 / 结论 / 未决问题
收件箱 txt/md（微信、钉钉）──┘                                                   │
                                          ┌──────────────────────────────────────┤
                                          v                                      v
                   图：chats-YYYY-MM-DD（kind=chatitem，-MENTIONS-> person / repo）  日报：dev-notes/每日聊天/YYYY-MM-DD.md
                                                                                 （PR 状态走 gh、话题链到 台账.md / README.md）
```

```bash
bin/kg chats -date 2026-12-17 -dry   # 只列要读的会话与消息条数，不调模型、不写库、不动收件箱
bin/kg chats                         # 处理昨天（Asia/Shanghai）
bin/kg chats -since-last             # 从上次成功日期的下一天补到昨天（最多 7 天，更早的提示用 -date 补）
```

- **飞书**：当天有消息的会话都读；排除机器人单聊、「全员群」、people.yaml 的 `chat_ignore`（会话名或 chat_id）；
  当天全是机器人消息的会话不调模型；单会话单日超过 400 条只读最近 400 条并在日报备注
- **收件箱** `~/Documents/work-kg-inbox/`：txt / md 一个文件一个会话，文件名即会话名（`2026-12-17-微信-张三.txt`），
  有日期归那天、没有归修改日；处理成功移到 `done/<日期>/`（重跑同一天仍会读）。png / jpg 只在日报列「待人工转文字」，列完同样移到 `done/<日期>/`；
  与已归档文件重名的不处理，日报提示改名后重跑。收件箱不会被 `kg docs` 收成文档（即使它在某个 docs 来源目录之下）
- **不存聊天全文**：图里与日报里只有抽取条目 + 会话名 + 日期 + 原消息链接；抽取缓存（`~/.local/share/work-kg/chats/cache.json`）也只存条目与失败计数；缓存键含模型名，换模型会重抽
- **状态**：`~/.local/share/work-kg/chats/state.json` 的 `last_success` 只按日期连续推进，某天有会话失败就停在前一天，下次重跑（成功的会话走缓存）；
  同一会话同一天连续失败 3 次后跳过（日报备注「连续失败已跳过」），不再挡推进；`-date` 跑今天或以后的日子不推进（当天没过完）
- **定时**：`scripts/com.workkg.chats.plist`（工作日 8:30 跑 `scripts/kg-morning.sh`：`kg chats -since-last` → `kg sessions -recent-days 3`（增量，只看近 3 天动过的会话）→ `kg today`，前一步失败不挡后一步；日志 `~/.local/share/work-kg/chats/run.log`），启用方法见文件头注释
- 可选配置 config.json `chats`：`inbox` `topics_dir`（默认 docs 里的 dev-notes）`report_dir` `data_dir` `concurrency`；模型与网关沿用 `sessions`

## 每日工作

```
聊天抽取(近 3 天，图) ─┐
PR 看板(pr-board.py + gh 请我评审) ─┤
台账「待用户/待你/等用户」行 ─┤                          ┌─> dev-notes/每日工作/YYYY-MM-DD.md
MEMORY.md 在途「待」 ─┼─> 候选(c1..cN) ─> 规则打分 ─> 模型挑 Top3 ─┤
会话待办(近 3 天，图) ─┤                (失败退回规则)          └─> 同名 .json（items[]）
上个工作日起 git log + gh 合并 ─┤
飞书群成员(按天缓存) ─┘──> 人员动态
```

```bash
bin/kg today -dry               # 打印到终端，不调模型、不写文件
bin/kg today                    # 今天（Asia/Shanghai）
bin/kg today -date 2026-12-17   # 指定日期（昨日进度 = 上一个工作日 0 点到当天 0 点，周一覆盖周五~周日）
```

- **六节**：① 别人在等我（谁、等什么、等了几天、原消息 / PR 链接）② 建议先做（≤3 条，每条一句理由 + 下一步）
  ③ 其余待办（按来源分组）④ 昨日进度（上一个工作日起：各仓非合并提交、合并的 PR、聊天里定下的事、窗口内看起来已处理的）⑤ 挂着等我拍板（台账、记忆在途）
  ⑥ 人员动态（不在 people.yaml 的新面孔，角色标「推断」；名单内 7 天被提到最多的人）；末尾是数据源状态（成功 / 失败 / 条数）与模型花费
- **排序规则**：① 别人在等我且已等 ≥1 天 ② 正式服 / 线上风险 ③ 我的 PR 有冲突或新反馈 ④ 等我拍板 / 写了卡点 ⑤ 其它；
  后续聊天看起来已处理的（同会话、后一天、相似结论或同一 PR）沉底并标出。模型只能引用候选 id，编造的丢掉，缺理由用规则补
- **聊天去重**：同会话、同类型、正文字符二元组相似度 ≥0.5 只留最早一条（等待天数从最早算）
- **跨来源合并**：同一条飞书消息（openChatId + position）在几个来源都出现时合成一条；聊天 / 台账等只提到一个 PR
  （`owner/repo#N`，短写如 `console#779` `5.0-web#37` 按 people.yaml repos + 看板里见到的仓唯一后缀归一；只写 `#N` 的不算）时，
  挂到看板上唯一对应的那条 PR；提到多个 PR 的不挂，PR 看板的条目之间永不合并。合并后列出「同一件事还见于」；每条只出现在一节：建议先做 > 别人在等我 > 其余待办 > 等我拍板
  （进了建议先做的等待项，第 1 节只留一行「另有 N 件已列进建议先做」）
- **会话待办**：只取近 3 天有更新、且抽取覆盖到当前内容的会话（与 `kg sessions` 缓存同口径：文件大小 + mtime）；抽取后又有新内容或从没抽过的不进清单，数量写进数据源状态
- **台账**：每行的日期取上面最近一个带日期的标题行（正文里的日期、晚于今天的日期不算）；只看每份台账最新日期那段（含前一天），整份 14 天没更新的跳过；已标 ✅ / 已完成 / 已合 / 删除线、「待用户定：无」不取；「待用户定」标题下的条目都取
- **新人员**：飞书名字不在 people.yaml（含别名）且「条目里被提到次数 + 所在活跃群数」≥2；确认后写进 people.yaml 再 `kg people`
- **单源失败不挡整份**：每个来源独立跑（含 panic），失败只进末尾状态；pr-board.py 失败时用 `~/.claude/state/pr-board.txt` 缓存
- **缓存**：`~/.local/share/work-kg/today/members.json`（群成员，按天）、`rank-cache.json`（排序结果，键 = 模型 + 提示词版本 + 候选内容哈希，重跑同一份不再花钱）
- 可选配置 config.json `today`：`report_dir` `data_dir` `pr_board` `pr_cache` `memory_index` `ledger_globs`

## 事项

清单里的一行每天重新汇总；「事项」是跨天的同一件事，编号 `it-0001` 起不回收，`kg today` 每次跑完更新。

```
今天的候选(合并后) ─> 强键 ─> 模型(一次) ─> 文本相似兜底 ─> 挂到事项 / 新建
                     │          │只认真实 id      │模型失败或 -dry 时
                     │          └─ 同人优先 ──────┘
                     └ 同一条痕迹：PR 号 / 台账同文件且整行相似 ≥0.8（行号漂移也认）/
                       聊天同节点，或同消息·同会话 + 同类型 + 正文相似 ≥0.5 / 会话 jsonl 路径+行号；
                       或 PR 组与某事项完全相同且唯一；命中多件挂到编号最小的，其余件里这条标「并入 it-xxxx」了结
事项 ─> 查 PR(gh pr view，含别人的，并发 4、单个 20s 超时，失败只记不关) ─> 读台账 / 聊天 / 记忆 ─> 定状态 ─> items.json + 图
        └──────────────────── 非 -dry 时全程持 items.json.lock（flock，最多等 60s，拿不到只跳过事项，清单照出）
```

- **状态**：新来的 / 等我 / 等别人 / 在做 / 已完成；不设沉寂，没关的一直留在清单里。
  等我 = 有人等我回复 / 等我拍板 / 请我评审；在做 = 我的待办、会话待办、我的 PR 冲突 / 待合 / 报错；等别人 = 只剩还开着的 PR；同时有取等我 > 在做 > 等别人
- **关闭**：事项关闭 ⇔ 它的每条痕迹都已了结，关闭原因是各条的了结原因。各来源的了结信号：
  PR 看板痕迹 = 这个 PR 已 MERGED / CLOSED（查不到的算未知）；
  台账行 = 标了完成（✅ / 已完成 / 已合 / 删除线），或被后面同话题的行取代（提到同一个 PR 或正文相似 ≥0.3，并写了「均合 / 已合并 / 已上线 / 作废」等），
  或行 / 文件已消失，或它提到的 PR 全部合并 / 关闭；
  聊天 = 后续聊天看起来已处理：抽取时的 FollowUp，或同一会话里晚于这条痕迹首次挂上那天的结论 / 决策（不限 3 天窗口，
  与正文相似 ≥0.3 或提到同一个 PR；提到的 PR 合了不算）；
  记忆 = 本次 MEMORY.md 读成功且该文件已不在「在途」里（读失败不关；只认消失，不判内容改写）；
  会话 = 没有了结信号；同一条痕迹已并到编号更小的事项 = 「并入 it-xxxx」
- **重新打开**：已完成的事项又挂上新痕迹（又有人提）→ 按信号回到 等我 / 在做 / 等别人，历史里记「重新打开」
- **不桥接**：候选和事项都带 PR 时，两组 PR 必须完全相同才挂，所以提到多个 PR 的条目单独成事项；
  配对逐条应用时按双方已累积的 PR 组重判，链式（a→b→事项）与扇入（a、b→同一事项）也不会把两组不同 PR 汇进一件；
  没 PR 的条目可以由模型 / 文本挂到带 PR 的事项上，PR 合并只了结 PR 那几条痕迹，挂进来的聊天 / 待定点不会被连带关掉
- **日报**：每条带 `item_id` `opened` `days_open` `status`（JSON 只加字段），md 行尾「it-0003（等我，自 MM-DD 已挂 N 天）」（天数从这件事最早一条痕迹算起，正文里「某人等 N 天」只算那条消息），天数按 Asia/Shanghai 自然日；
  已完成的不进待办；当天关掉的进「7. 昨天关掉的」（节键 `closed`，`summary.counts` 同步）
- **存储**：真值 `~/.local/share/work-kg/today/items.json`（临时文件 + rename 原子写；损坏或编号重复时报错不覆盖、跳过事项，清单照出；
  `next` 缺失或偏小自动抬到最大编号 +1；记 `last_run`，传入日期早于它时只算不写，数据源状态里提示）；
  每次整体写进图（来源 `items`）：`item:it-0001` 节点，MENTIONS → 人，TRACKS → 图里已有的聊天 / 会话节点（不存在的不连）。
  `-dry` 不调模型（用文本相似）、不写 items.json 与图
- 查：`kg_item it-0003`（`it-3` 也认）或 `kg_item 卡包 赵雨蕾` → 状态、首次出现、已挂天数、关闭原因、状态历史、全部痕迹（来源、位置 / 链接、人）

## 已知缺口

- 事项：仓名短写对上两个仓（cronjob、ai-chat 在 5.0 与 Vela 各一个）时看上下文里出现哪一边独有的词（vela / myvitals50）定，两边都没有就查不了 PR 状态；
  台账行提到的 PR 全合就算了结，不分这一行是不是还写了别的待定点（12-18 的 :259 即如此，同件里的聊天痕迹会让事项继续开着）；
  挂了会话待办的事项永远不会自动关（会话没有了结信号）；记忆在途只认「文件不再在在途里」，同一文件改写了内容不算了结；
  聊天痕迹按同会话后来的相关结论了结，相关性靠正文相似 ≥0.3 或同一个 PR，措辞差得远的结论认不出

- 会话尾段抽取：模型看不到尾段之前超过 2000 字的前文，跨很远的指代可能抽偏；旧条目不会因后文推翻而撤回（`kg today` 用同话题的后续结论判覆盖）
- 每日工作：人员「提到次数」按抽取条目计、不是消息条数；
  昨日合并只查我开的 PR（我替别人合的查不到）；台账「待用户」靠关键词，状态流水行也会被捡到；pr-board.py 现跑约 30 秒
- 每日聊天：截图不 OCR；「等我回复」靠模型读上下文判断，我在别的会话里回过的它看不到；只写 `#N` 的 PR 要会话里恰好出现一个仓才查状态

- 中间件对路由的影响不建模：改 auth 中间件里的调用，`kg_impact` 只报直接路由
- 经反射 / 函数值 / 内联 FuncLit 注册的处理函数看不到
- 会话按段抽取，段内看不到后文结论，早期待办可能已在后文解决
- 只建 Go 精确层；TS/Java/Python 交给 codebase-memory-mcp 等通用工具
