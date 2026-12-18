#!/bin/bash
# 工作日早上由 launchd 调（scripts/com.workkg.chats.plist）：抽昨天的飞书聊天 → 增量抽会话 → 出今日工作清单。
# 三步互不阻断：前面失败时 today 照跑（只是对应来源旧一些，清单末尾的数据源状态会写出来）。
# 退出码：任一步失败就非 0，launchd 日志里能看到是哪一步。
set -u
cd "$(dirname "$0")/.." || exit 1
KG=./bin/kg
rc=0

echo "== $(date '+%F %T') kg chats -since-last"
if ! "$KG" chats -since-last; then
	echo "!! kg chats 失败，继续跑 kg today"
	rc=1
fi

echo "== $(date '+%F %T') kg sessions -recent-days 3"
# 增量：大小 + mtime 没变的跳过；只在文件尾部追加的只抽新增尾段（带约 2000 字前文作上下文）；
# 从没抽过、或前缀被改写 / 截断的才整段抽。抽取调网关，有花费
if ! "$KG" sessions -recent-days 3; then  # 与 kg today 的会话窗口一致，更早的会话不抽
	echo "!! kg sessions 失败，继续跑 kg today（会话待办只用已抽取的）"
	rc=1
fi

echo "== $(date '+%F %T') kg today"
if ! "$KG" today; then
	echo "!! kg today 失败"
	rc=1
fi
exit "$rc"
