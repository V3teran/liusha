#!/usr/bin/env bash
# scripts/dev/e2e.sh [profile…] — 跑 e2e 触发器（host 侧）；自动管理 dev 栈生命周期
# 流程：清空 db/redis → 关 service → 清宿主组件日志 → 重启 service → 等 healthz → 跑 e2e
# 用法（剧本定义见 cmd/e2e/profiles.go）：
#   ./scripts/dev/e2e.sh             # 不带参 = 按字典序跑全部剧本
#   ./scripts/dev/e2e.sh xss         # XSS 专项扫描
#   ./scripts/dev/e2e.sh full        # 综合开放性扫描：开放性 brief 压测 LLM 自主 recon
#   ./scripts/dev/e2e.sh xss full    # 多选（空格分隔，按参数顺序串行）
#   靶机地址经 LIUSHA_E2E_TARGET 给出（本地 DVWA 的根地址，只接受 localhost 或回环 / 内网 IP）
#
# 清空范围（每次执行都做一次）：
#   - postgres：运行时表动态 TRUNCATE（豁免用户配置/登录资产/迁移台账）
#   - redis：FLUSHDB；并立即 XGROUP CREATE MKSTREAM 重建 ingestor consumer group
#   - 日志：先关 service，再删数据目录 logs/ 下宿主三个组件（proxy / api / runner）的日志——
#     确保文件句柄已释放，新 service 写干净日志；同目录里沙盒容器的日志不动
#   - 任务工作区：删数据目录 workspace/ 下的全部批次目录——任务表已清空，留下的目录没有对应的
#     批次与任务，工作空间页只能按 ID 显示它们
#   - 附件暂存：删数据目录 staging/ 下的全部内容（会话与任务都没了，暂存件没有归属）

set -euo pipefail
cd "$(dirname "$0")/../.."

PG_CONTAINER="${LIUSHA_E2E_PG_CONTAINER:-liusha-postgres}"
REDIS_CONTAINER="${LIUSHA_E2E_REDIS_CONTAINER:-liusha-redis}"
HEALTHZ_WAIT_SECONDS="${HEALTHZ_WAIT_SECONDS:-120}"  # 含编译 liusha 的时间

# .env 与宿主侧连接（与 run-svc.sh 同一份）。
# shellcheck source=scripts/dev/env.sh
. scripts/dev/env.sh
LOG_DIR="$LIUSHA_DATA_DIR/logs"
WORKSPACE_DIR="$LIUSHA_DATA_DIR/workspace"
STAGING_DIR="$LIUSHA_DATA_DIR/staging"
export LIUSHA_E2E_API_BASE="${LIUSHA_E2E_API_BASE:-http://localhost:8580}"  # 与 run-svc.sh 默认端口一致
# 靶机：本地 DVWA 的根地址（回环或内网 IP，cmd/e2e 校验）。清库之前就查，缺了不白清一次库。
: "${LIUSHA_E2E_TARGET:?未设置 LIUSHA_E2E_TARGET：给出本地靶机的根地址，如 http://192.168.1.5:34280}"

echo "===== 1/6 跑 migrate（确保 schema 跟得上代码改动）====="
# migrate 必须在 TRUNCATE 之前——否则代码里新增的表（如 finding_relation）尚未创建，
# TRUNCATE 是原子的会整体失败，旧数据残留 → session 复用、finding 累积、e2e 不可信。
# make migrate 幂等：已应用的 noop。
if make migrate 2>&1 | tail -5; then
  echo "  ✓ migrate 完成（含已应用的 noop）"
else
  echo "  ✗ migrate 失败 — 看上面输出"
  exit 1
fi

echo ""
echo "===== 2/6 清空 db / redis ====="

# postgres：运行时表 TRUNCATE（schema 保留）。
# 表清单从 information_schema 动态枚举——手写清单会随 schema 演化腐烂。
# 豁免三类（schema 变更时人工复核这份清单）：
#   - schema_migrations：golang-migrate 台账
#   - 配置：agent 与系统设置的自定义（agent_override、setting_override）、
#     技能与场景（skill、scenario：内置与自建同表，内置由 migrate 同步）、LLM 接入（llm_provider、
#     llm_role_route、retrieval_model）与工具目录（tool）——清掉等于让操作者重新配置一遍
#   - 登录资产（account/account_session）：清了把操作者锁在门外
# 其余（task/finding/conversation/llm_invocation/message/...）全部清空，
# CASCADE 抹平 FK 顺序，RESTART IDENTITY 让 seq 从 1 重新计数。
EXCLUDED="'schema_migrations','agent_override','skill','scenario','setting_override','tool','llm_provider','llm_role_route','retrieval_model','account','account_session'"
TABLES=$(docker exec "$PG_CONTAINER" psql -U liusha -d liusha -tAc \
  "SELECT string_agg(table_name, ', ' ORDER BY table_name) FROM information_schema.tables \
   WHERE table_schema = 'public' AND table_name NOT IN (${EXCLUDED})")
if [ -z "$TABLES" ]; then
  echo "  ✗ 动态枚举业务表为空——schema 异常，中止"
  exit 1
fi
if ! docker exec "$PG_CONTAINER" psql -U liusha -d liusha -c \
    "TRUNCATE TABLE ${TABLES} RESTART IDENTITY CASCADE;"; then
  echo "  ✗ postgres TRUNCATE 失败 — 看上面 psql 错误（常见原因：容器不在 / schema 不一致 / migrate 未跑）"
  exit 1
fi
echo "  ✓ postgres 业务表已 truncate（$(echo "$TABLES" | awk -F', ' '{print NF}') 张）"

# redis FLUSHDB → 立即重建 ingestor consumer group
if docker exec "$REDIS_CONTAINER" redis-cli -a "$LIUSHA_REDIS_PASSWORD" FLUSHDB >/dev/null 2>&1; then
  echo "  ✓ redis FLUSHDB"
  docker exec "$REDIS_CONTAINER" redis-cli -a "$LIUSHA_REDIS_PASSWORD" --no-auth-warning XGROUP CREATE liusha:traffic_snapshots liusha-ingestor 0 MKSTREAM \
    >/dev/null 2>&1 || true
  echo "  ✓ ingestor consumer group 已重建（XGROUP CREATE MKSTREAM）"
else
  echo "  ⚠ redis FLUSHDB 失败（容器 $REDIS_CONTAINER 不在？）"
fi

echo ""
echo "===== 3/6 关旧 service（按端口找 PID） ====="
for port in 8588 8580 8590; do
  pid=$(lsof -nP -iTCP:"$port" -sTCP:LISTEN -t 2>/dev/null | head -1) || true
  if [ -n "$pid" ]; then
    kill "$pid" 2>/dev/null || true
  fi
done
sleep 1
for port in 8588 8580 8590; do
  pid=$(lsof -nP -iTCP:"$port" -sTCP:LISTEN -t 2>/dev/null | head -1) || true
  if [ -n "$pid" ]; then
    kill -9 "$pid" 2>/dev/null || true
  fi
done
# pkill 兜底：runner 启动若 healthz :8590 端口冲突会保留进程但不绑端口
# → lsof 找不到 → 老进程留下与 asynq 抢任务。-9 强杀全部 runner 进程。
pkill -9 -f 'liusha runner' 2>/dev/null || true
# run-svc.sh 包装进程残留回收：其结尾 tail -F 会让脚本在端口清理后仍存活，
# 跨轮累积（其 cleanup trap 会按 PID 清理各自子进程，先 SIGTERM 再 -9）
pkill -f 'dev/run-svc.sh' 2>/dev/null || true
sleep 1
pkill -9 -f 'dev/run-svc.sh' 2>/dev/null || true
sleep 1
echo "  ✓ 旧 service 已关停（端口 8588/8580/8590 释放 + runner 进程兜底 pkill）"

echo ""
echo "===== 4/6 清宿主组件日志与任务工作区（fd 已释放，rm 真正删除）====="
removed=0
shopt -s nullglob 2>/dev/null || true
# 每个组件的全部日志文件：编号的几份（runner-2.log）与轮转出来的旧文件（runner-<时间>.log[.gz]）；
# 占编号用的 .locks 目录不删（锁文件删了再锁会让两份拿到同一个编号）
for f in "$LOG_DIR"/proxy*.log* "$LOG_DIR"/api*.log* "$LOG_DIR"/runner*.log* \
         "$LOG_DIR"/proxy.stderr "$LOG_DIR"/api.stderr "$LOG_DIR"/runner.stderr; do
  rm -f "$f" 2>/dev/null && removed=$((removed + 1))
done
echo "  ✓ $LOG_DIR 下宿主组件日志已清空（删 ${removed} 个文件）"
# 工作区按批次 / 任务归档，任务表已清空即全部成为孤儿目录（只删批次目录，工作区根保留）
if [ -n "${LIUSHA_DATA_DIR:-}" ] && [ -d "$WORKSPACE_DIR" ]; then
  batches=("$WORKSPACE_DIR"/*/)
  for d in "${batches[@]}"; do rm -rf -- "$d"; done
  echo "  ✓ $WORKSPACE_DIR 下任务工作区已清空（删 ${#batches[@]} 个批次目录）"
fi
# 附件暂存在 api 本机：会话与任务都清空了，留下的暂存件没有归属（整棵删掉，暂存根由 api 自己建）
if [ -n "${LIUSHA_DATA_DIR:-}" ] && [ -d "$STAGING_DIR" ]; then
  rm -rf -- "${STAGING_DIR:?}"/* 2>/dev/null || true
  echo "  ✓ $STAGING_DIR 下附件暂存已清空"
fi

echo ""
echo "===== 5/6 重启 service ====="
nohup ./scripts/dev/run-svc.sh >/tmp/liusha-run-svc.out 2>&1 &
RUN_SVC_PID=$!
echo "  run-svc.sh background PID=${RUN_SVC_PID} (output: /tmp/liusha-run-svc.out)"

# 等 healthz 全部 200（最多 HEALTHZ_WAIT_SECONDS 秒）
echo "  等 healthz 全部上线（最多 ${HEALTHZ_WAIT_SECONDS}s）..."
deadline=$((SECONDS + HEALTHZ_WAIT_SECONDS))
while [ $SECONDS -lt $deadline ]; do
  api_ok=0; runner_ok=0; proxy_ok=0
  curl -sf -m 2 "${LIUSHA_E2E_API_BASE}/healthz" >/dev/null 2>&1 && api_ok=1
  curl -sf -m 2 http://localhost:8590/healthz >/dev/null 2>&1 && runner_ok=1
  # proxy 无 healthz HTTP（纯 MITM）——探 TCP 8588 mitm 口是否在听。
  nc -z localhost 8588 2>/dev/null && proxy_ok=1
  if [ "$((api_ok + runner_ok + proxy_ok))" -eq 3 ]; then
    echo "  ✓ 3 service 全部 healthy"
    echo ""
    echo "  📊 前端：web/（本仓）→ make run-web（/api 代理到本 api；登录 admin / $LIUSHA_ADMIN_INITIAL_PASSWORD，dev 默认 changeme-admin-pass）"
    echo "     task_id 跑完 e2e 后从 finding 表查："
    echo "       docker exec ${PG_CONTAINER} psql -U liusha -d liusha -c \\"
    echo "         \"SELECT DISTINCT task_id FROM finding ORDER BY task_id;\""
    break
  fi
  sleep 2
done
if [ $SECONDS -ge $deadline ]; then
  echo "  ✗ healthz 等待超时（${HEALTHZ_WAIT_SECONDS}s）— api=$api_ok runner=$runner_ok proxy=$proxy_ok"
  echo "  → 看 /tmp/liusha-run-svc.out 与 $LOG_DIR/*.stderr"
  exit 1
fi

echo ""
if [ $# -eq 0 ]; then
  echo "===== 6/6 跑 e2e 触发器 profile=ALL（约 2-12 分钟，串行跑全部）====="
else
  echo "===== 6/6 跑 e2e 触发器 profile=[$*]（约 1-6 分钟/个）====="
fi
go run ./cmd/e2e "$@"
RC=$?

echo ""
if [ $RC -eq 0 ]; then
  echo "🎉 e2e PASS"
  echo ""
  echo "📊 看图："
  echo "  前端：web/（本仓）→ make run-web（/api 代理到本 api）"
  echo "  task 列表："
  echo "    docker exec ${PG_CONTAINER} psql -U liusha -d liusha -c \\"
  echo "      \"SELECT id, target_host, substr(goal,1,40), status FROM task ORDER BY created_at DESC;\""
else
  echo "✗ e2e 失败（exit $RC = 失败的 profile 数）"
  echo "  排查："
  echo "    1. $LOG_DIR/runner.log 看 ReAct 循环是否跑"
  echo "    2. docker exec ${PG_CONTAINER} psql -U liusha -d liusha -c \\"
  echo "       'SELECT severity, class, host, summary FROM finding ORDER BY created_at DESC;'"
  echo "    3. 前端看图：web/（本仓）→ make run-web（/api 代理到本 api）"
fi

exit $RC
