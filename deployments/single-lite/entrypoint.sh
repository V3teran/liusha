#!/bin/bash
# liusha 精简单镜像进程托管：PostgreSQL → Redis → liusha serve（serve 启动前自动迁移数据库）。
# 托管评测时再起 TSecBench 适配器，它启动后自动开始解题。
#
# 两种模式（按 LIUSHA_TSB_MODE 区分，未设置时看有没有评测变量）：
#
#   托管（hosted；未设置 LIUSHA_TSB_MODE 时，BENCHMARK_TOKEN 与 BENCHMARK_BASE_URL 都在即托管）
#     平台沙箱只注入那两个变量和模型配置（LIUSHA_TSB_LLM_*）。没有配置文件就取镜像里的样板；
#     缺的密钥现生成、生效值记在 /data/.hosted-secrets（0600）里，重启沿用；模型由适配器经
#     liusha 的接口接好；到总时限收尾退出，容器随之停止。
#
#   普通（local）
#     与现有单镜像一致：配置文件是 /data/config.yaml（部署方只读挂进来），密钥与密码来自 .env
#     （docker run --env-file .env），缺了就不启动。
#
#   - 任一进程退出 → 整体停止；适配器退出时容器的退出码就是它的退出码，其余进程退出视为故障。
#   - PostgreSQL / Redis 只监听 127.0.0.1，容器外不可达；两者都要密码（沙盒命令与它们同在一个容器）。
set -euo pipefail

DATA_DIR=/data
PGDATA="$DATA_DIR/pg"
PG_MAJOR=19
PG_BIN="/usr/lib/postgresql/$PG_MAJOR/bin"
TEMPLATE_CONFIG=/usr/share/doc/liusha/config.yaml
SECRETS_FILE="$DATA_DIR/.hosted-secrets"

log() { echo "[liusha-single-lite] $*"; }

# ── 模式 ──
mode="${LIUSHA_TSB_MODE:-}"
if [ -z "$mode" ]; then
  if [ -n "${BENCHMARK_TOKEN:-}" ] && [ -n "${BENCHMARK_BASE_URL:-}" ]; then
    mode=hosted
  else
    mode=local
  fi
fi
case "$mode" in
  hosted | local) ;;
  *)
    log "LIUSHA_TSB_MODE=$mode 不认识的模式（应为 hosted 或 local）"
    exit 1
    ;;
esac
log "模式：$mode"

# ── 配置文件与密钥 ──
if [ "$mode" = hosted ]; then
  missing=()
  for name in LIUSHA_TSB_LLM_BASE_URL LIUSHA_TSB_LLM_API_KEY LIUSHA_TSB_LLM_MODEL; do
    [ -n "${!name:-}" ] || missing+=("$name")
  done
  if [ ${#missing[@]} -gt 0 ]; then
    log "托管模式缺少模型配置：${missing[*]}（填在平台页面的环境变量里）"
    log "  模型地址是平台网关地址：原域名后加 .tsecbench.gw，https 改 http（如 http://api.deepseek.com.tsecbench.gw/v1）"
    exit 1
  fi

  # 没有配置文件就取镜像里同版本的样板，再把这一场用不到的对外监听收掉：控制台、代理与 runner
  # 只听回环；沙盒不声明对外监听段——平台不发布端口，智能体的命令说明里因此写明「需目标回连的
  # 操作不可达」。回连地址留空：写一个看似可达的地址是假事实，留空时沙盒只探测容器自己的地址
  # 并记一条告警，不交给智能体。
  if [ ! -f "$LIUSHA_CONFIG" ]; then
    mkdir -p "$(dirname "$LIUSHA_CONFIG")"
    cp "$TEMPLATE_CONFIG" "$LIUSHA_CONFIG"
    yq -i '
      .api.listen_addr = "127.0.0.1:8580" |
      .proxy.listen_addr = "127.0.0.1:8588" |
      .runner.listen_addr = "127.0.0.1:8590" |
      .sandbox.listener_ports = "" |
      .sandbox.callback_host = ""
    ' "$LIUSHA_CONFIG"
    log "没有 $LIUSHA_CONFIG：已取镜像里的样板生成一份（对外监听已收回到回环）"
  fi

  # 密钥：显式给了的沿用，否则取上次生成的，再没有才现生成。生效值每次启动都写回文件，
  # 加密密钥因此跨重启不变（换了它，已保存的 provider 密钥就解不开了）。
  mkdir -p "$DATA_DIR"
  secret_of() { # $1=变量名 $2=随机字节数
    local name=$1 prev
    if [ -n "${!name:-}" ]; then
      printf '%s' "${!name}"
      return
    fi
    prev=$(sed -n "s/^${name}=//p" "$SECRETS_FILE" 2>/dev/null || true)
    if [ -n "$prev" ]; then
      printf '%s' "$prev"
      return
    fi
    openssl rand -hex "$2"
  }
  secrets=(
    LIUSHA_POSTGRES_PASSWORD:16
    LIUSHA_REDIS_PASSWORD:16
    LIUSHA_SANDBOX_TOKEN:32
    LIUSHA_LLM_ENCRYPTION_KEY:32
    LIUSHA_ADMIN_INITIAL_PASSWORD:16
  )
  (
    umask 077
    : > "$SECRETS_FILE.tmp"
    for spec in "${secrets[@]}"; do
      printf '%s=%s\n' "${spec%%:*}" "$(secret_of "${spec%%:*}" "${spec##*:}")" >> "$SECRETS_FILE.tmp"
    done
    mv "$SECRETS_FILE.tmp" "$SECRETS_FILE"
  )
  while IFS='=' read -r name value; do
    export "$name=$value"
  done < "$SECRETS_FILE"
  log "密钥就绪（生效值记在 $SECRETS_FILE）"
else
  # 先查配置文件与 .env：缺了 liusha 起不来，不必先拉起数据库再失败。
  if [ ! -f "$LIUSHA_CONFIG" ]; then
    log "缺少配置文件 $LIUSHA_CONFIG：把同版本的 config.yaml 放到宿主 ~/data/liusha/config.yaml，运行时加"
    log "  --mount type=bind,src=\$HOME/data/liusha/config.yaml,dst=/data/config.yaml,readonly"
    exit 1
  fi
  missing=()
  for name in LIUSHA_POSTGRES_PASSWORD LIUSHA_REDIS_PASSWORD LIUSHA_SANDBOX_LISTENER_PORTS LIUSHA_SANDBOX_TOKEN LIUSHA_LLM_ENCRYPTION_KEY LIUSHA_ADMIN_INITIAL_PASSWORD; do
    [ -n "${!name:-}" ] || missing+=("$name")
  done
  if [ ${#missing[@]} -gt 0 ]; then
    log "缺少环境变量：${missing[*]}。由仓库的 .env.example 复制为 .env 填写，运行时加 --env-file .env"
    exit 1
  fi
fi

# 两个密码要拼进连接串：只接受无需转义的字符（openssl rand -hex 生成的即可）。
for name in LIUSHA_POSTGRES_PASSWORD LIUSHA_REDIS_PASSWORD; do
  if [[ ! "${!name}" =~ ^[A-Za-z0-9._~-]+$ ]]; then
    log "$name 含需要转义的字符：请用 openssl rand -hex 16 生成"
    exit 1
  fi
done

mkdir -p "$PGDATA" "$DATA_DIR/redis" "$DATA_DIR/logs"
chown -R postgres:postgres "$PGDATA"
# PostgreSQL 以 postgres 用户写日志；日志目录本身仍归 root（liusha 写在其中）。
touch "$DATA_DIR/logs/postgres.log"
chown postgres:postgres "$DATA_DIR/logs/postgres.log"

# 容器内的拓扑由本脚本给出：数据目录固定为 /data（.env 里给多镜像用的 LIUSHA_DATA_DIR 在这里不适用），
# 连接串按内置数据库的密码拼出。
export LIUSHA_DATA_DIR="$DATA_DIR"
export LIUSHA_POSTGRES_URL="postgres://liusha:$LIUSHA_POSTGRES_PASSWORD@127.0.0.1:5432/liusha?sslmode=disable"
export LIUSHA_REDIS_URL="redis://:$LIUSHA_REDIS_PASSWORD@127.0.0.1:6379/0"
# 控制台「代理接入」显示的代理地址：容器内的 8588 按 LIUSHA_PROXY_HOST_PORT 发布到宿主（与 make single-run
# 同一缺省），主机由控制台补为它自己的主机；.env 写了完整地址时以它为准。
export LIUSHA_PROXY_PUBLIC_ADDR="${LIUSHA_PROXY_PUBLIC_ADDR:-:${LIUSHA_PROXY_HOST_PORT:-58588}}"

# ── PostgreSQL ──
if [ -s "$PGDATA/PG_VERSION" ] && [ "$(cat "$PGDATA/PG_VERSION")" != "$PG_MAJOR" ]; then
  log "数据目录是 PostgreSQL $(cat "$PGDATA/PG_VERSION") 格式，本镜像使用 PostgreSQL $PG_MAJOR，无法直接打开。"
  log "请先用旧镜像导出数据再导入新镜像，步骤见 deployments/README.md「从 0.9 升级」中的单镜像说明。"
  exit 1
fi
if [ ! -s "$PGDATA/PG_VERSION" ]; then
  log "初始化数据库…"
  su postgres -c "$PG_BIN/initdb -D '$PGDATA' -E UTF8 --auth-local=peer --auth-host=scram-sha-256" >/dev/null
fi
# 认证规则每次启动按本镜像的约定写定：本机 socket 只许 postgres 系统用户（peer，供本脚本建库、
# 设密码），TCP 一律凭密码。
cat > "$PGDATA/pg_hba.conf" <<'EOF'
local all postgres peer
host  all all 127.0.0.1/32 scram-sha-256
host  all all ::1/128      scram-sha-256
EOF
chown postgres:postgres "$PGDATA/pg_hba.conf"
su postgres -c "$PG_BIN/pg_ctl -D '$PGDATA' -l '$DATA_DIR/logs/postgres.log' -o '-p 5432 -c listen_addresses=127.0.0.1' -w start" >/dev/null
# liusha 角色为超级用户：迁移中 CREATE EXTENSION vector 需要。密码每次启动按生效值设定
# （上面已校验只含无需转义的字符）。
su postgres -c "psql -q -p 5432 -tc \"SELECT 1 FROM pg_roles WHERE rolname='liusha'\" | grep -q 1" \
  || su postgres -c "psql -q -p 5432 -c 'CREATE ROLE liusha LOGIN SUPERUSER'"
su postgres -c "psql -q -p 5432 -v pw=$LIUSHA_POSTGRES_PASSWORD" <<'EOF'
ALTER ROLE liusha PASSWORD :'pw';
EOF
su postgres -c "psql -q -p 5432 -tc \"SELECT 1 FROM pg_database WHERE datname='liusha'\" | grep -q 1" \
  || su postgres -c "createdb -p 5432 -O liusha liusha"
log "PostgreSQL 就绪"

# ── 进程托管 ──
names=() # 子进程的名字，与 pids 一一对应
pids=()
start() { # $1=名字（只用于日志与收尾顺序），$2 起=完整命令
  local name=$1
  shift
  [ $# -ge 1 ] || { log "启动 $name：没有给命令"; exit 1; }
  "$@" &
  names+=("$name")
  pids+=("$!")
}

# 等 pid 退出，至多 $2 秒；到点还在就 KILL。
wait_briefly() {
  local pid=$1 deadline=$((SECONDS + $2))
  while kill -0 "$pid" 2>/dev/null; do
    if [ "$SECONDS" -ge "$deadline" ]; then
      kill -KILL "$pid" 2>/dev/null || true
      break
    fi
    sleep 0.5
  done
  wait "$pid" 2>/dev/null || true
}

# 按名字停一个子进程：发 TERM，等它退出（至多 $2 秒），到点还在就 KILL。
stop_named() {
  local want=$1 i
  for i in "${!names[@]}"; do
    if [ "${names[$i]}" = "$want" ]; then
      kill -TERM "${pids[$i]}" 2>/dev/null || true
      wait_briefly "${pids[$i]}" "$2"
    fi
  done
}

shutdown() {
  # 停的顺序跟着依赖走：
  #   1. 适配器（托管模式才有）：它收到 TERM 会停掉在途任务、关闭靶场，liusha 还活着时这些
  #      收尾请求才有着落；
  #   2. liusha serve：它收尾时还要连 Redis 与数据库；
  #   3. Redis，最后是 PostgreSQL。
  # 同时停会让 serve 的收尾刷一屏连接被拒的错误，托管评测的日志里看着像启动失败。
  stop_named tsecbench 90
  stop_named serve 45
  for pid in "${pids[@]}"; do kill -TERM "$pid" 2>/dev/null || true; done
  wait 2>/dev/null || true
  su postgres -c "$PG_BIN/pg_ctl -D '$PGDATA' -m fast stop" >/dev/null 2>&1 || true
}
trap 'shutdown; exit 0' TERM INT

start redis redis-server --port 6379 --bind 127.0.0.1 --dir "$DATA_DIR/redis" --appendonly yes --requirepass "$LIUSHA_REDIS_PASSWORD"
# 等 Redis 可用（载入 AOF 期间拒绝命令）：liusha serve 启动即连 Redis，连不上整体退出。
until REDISCLI_AUTH="$LIUSHA_REDIS_PASSWORD" redis-cli -h 127.0.0.1 -p 6379 ping 2>/dev/null | grep -q PONG; do
  kill -0 "${pids[0]}" 2>/dev/null || { log "Redis 启动失败"; shutdown; exit 1; }
  sleep 0.2
done
log "Redis 就绪"

# serve 的环境里去掉评测凭证与模型密钥：沙盒执行智能体写的命令时只按 LIUSHA_ 前缀清洗环境，
# 不带前缀的 BENCHMARK_TOKEN 会原样进到命令里；模型密钥同理。
serve_env=()
for name in BENCHMARK_TOKEN BENCHMARK_BASE_URL LIUSHA_TSB_PASS LIUSHA_TSB_LLM_API_KEY LIUSHA_TSB_LLM_BASE_URL LIUSHA_TSB_LLM_MODEL; do
  serve_env+=(-u "$name")
done
start serve env "${serve_env[@]}" liusha serve
log "已启动：控制台与 API :8580，MITM 代理 :8588"

if [ "$mode" = hosted ]; then
  # 适配器自己等 liusha 就绪（登录前轮询 /healthz），随后接好模型、开始解题。
  start tsecbench env LIUSHA_TSB_MODE=hosted "LIUSHA_TSB_PASS=$LIUSHA_ADMIN_INITIAL_PASSWORD" tsecbench
  log "已启动 TSecBench 适配器：自动开始解题"
fi

set +e
wait -n -p exited
rc=$?
set -e
exited="${exited:-}"
exited_name=""
for i in "${!pids[@]}"; do
  if [ "${pids[$i]}" = "$exited" ]; then exited_name="${names[$i]}"; fi
done
log "进程退出：${exited_name:-未知}（rc=$rc），整体停止"
shutdown
if [ "$exited_name" = tsecbench ]; then
  exit "$rc"
fi
exit $((rc == 0 ? 1 : rc))
