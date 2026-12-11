#!/usr/bin/env bash
# scripts/ci/release-smoke.sh — 发布包冒烟：拿打好的压缩包，照 deployments/README「二进制」一节装一遍、用一遍。
#
# 发版此前止于编译、上传，发出去的包能不能装、能不能从上一版升上来，全靠发版后手工验证。这里把它接进发版流程
# （release.yml，上传之前）：两种情形各跑一遍，有一项不过就以非零退出——发布包不上传、镜像不推送。
#   fresh    全新安装：新包解压到空目录，照包里的 .env.example 填出 .env，接一个空库启动（serve 启动时迁移、
#            首次启动建管理员）→ 登录、核对各组件通 → 正常停止（退出码 0）。
#   upgrade  上一版升级：上一版的包先在空库上启动、登录、建一个场景，正常停止；换上新包（程序、config.yaml、
#            .env.example 取新包里的，.env 与数据目录沿用原来的）→ 再启动：升级前登录的会话仍然有效、建的场景
#            原样还在、版本已是新版 → 正常停止。
#
# 用法（包是 package.sh 的产物：linux / darwin 的 tar.gz，解压后只有一个顶层目录；在哪台机器上跑，包就得是那个平台的）：
#   scripts/ci/release-smoke.sh fresh   <新包.tar.gz> <新版本>
#   scripts/ci/release-smoke.sh upgrade <新包.tar.gz> <新版本> <上一版包.tar.gz> <上一版版本>
#
# 参数（环境变量；登记在 internal/config/envnames_test.go）：
#   LIUSHA_SMOKE_POSTGRES_URL   冒烟专用的 PostgreSQL（需带 pgvector）：会被迁移并写入，不要指向有数据的库
#   LIUSHA_SMOKE_REDIS_URL      冒烟专用的 Redis 地址（用库号隔开即可，如 redis://127.0.0.1:6379/1）
# 两种情形各用各的库与 Redis 库号，由调用方给。其余依赖：curl、python3、tar。
#
# 本机同时开着别的实例时，组件地址用产品自己的覆盖变量换端口：LIUSHA_API_LISTEN_ADDR、LIUSHA_PROXY_LISTEN_ADDR、
# LIUSHA_RUNNER_LISTEN_ADDR、LIUSHA_SANDBOX_LISTEN_ADDR，以及组件之间互找的 LIUSHA_RUNNER_URL、LIUSHA_SANDBOX_URL。
# 这六个变量原样转交给被测的程序，脚本也按同一组值去找各组件；其余继承来的 LIUSHA_ 变量一律不转交——进程环境里的
# 值盖过 .env，shell 里残留的连接串会让冒烟连到别的库上。

set -euo pipefail

usage() {
  cat >&2 <<'EOF'
用法：
  scripts/ci/release-smoke.sh fresh   <新包.tar.gz> <新版本>
  scripts/ci/release-smoke.sh upgrade <新包.tar.gz> <新版本> <上一版包.tar.gz> <上一版版本>
参数（环境变量）：LIUSHA_SMOKE_POSTGRES_URL、LIUSHA_SMOKE_REDIS_URL。详见文件开头的说明。
EOF
  exit 2
}

abspath() { case "$1" in /*) printf '%s\n' "$1" ;; *) printf '%s/%s\n' "$PWD" "$1" ;; esac; }

mode="${1:-}"
new_pkg=''; new_ver=''; prev_pkg=''; prev_ver=''
case "$mode" in
  fresh)   [ "$#" -eq 3 ] || usage; new_pkg="$(abspath "$2")"; new_ver="$3" ;;
  upgrade) [ "$#" -eq 5 ] || usage; new_pkg="$(abspath "$2")"; new_ver="$3"; prev_pkg="$(abspath "$4")"; prev_ver="$5" ;;
  *) usage ;;
esac
for f in "$new_pkg" "${prev_pkg:-}"; do
  [ -z "$f" ] || [ -f "$f" ] || { echo "找不到压缩包：$f" >&2; exit 2; }
done
for name in LIUSHA_SMOKE_POSTGRES_URL LIUSHA_SMOKE_REDIS_URL; do
  [ -n "${!name:-}" ] || { echo "缺少环境变量 ${name}（冒烟专用的库与 Redis，见文件开头）" >&2; exit 2; }
done
for cmd in curl python3 tar; do
  command -v "$cmd" >/dev/null 2>&1 || { echo "需要 $cmd" >&2; exit 2; }
done

# 等启动的上限取得宽：程序自己退出的话当场就知道，只有它挂住不退才会等满。
# 等停止的上限盖过 runner 排空（runner.drain_timeout_seconds 缺省 30 秒）与各层收尾。
READY_SECONDS=300
STOP_SECONDS=120

# 升级前建的场景：升级后它原样还在，才算升级没有丢数据。
SCENARIO_CODE='smoke-upgrade'
SCENARIO_BODY='升级冒烟：这一段正文是上一版写进去的，升级后应当原样还在。'

work="$(mktemp -d "${TMPDIR:-/tmp}/liusha-release-smoke.XXXXXX")"
server_pid=''
cleanup() {
  # 带着原来的退出码收尾：bash 3.2 的退出码取的是这段里最后一条命令的，不重申的话失败也会报成 0
  local code=$?
  if [ -n "$server_pid" ] && kill -0 "$server_pid" 2>/dev/null; then
    kill -KILL "$server_pid" 2>/dev/null || true
  fi
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT

# 取 JSON 的小工具：读标准输入。
#   get <路径>        取一个值；路径逐层用点分开，某一层是列表时对其中每个对象各取一次；没有这一项输出 <无>
#   has <路径> <值>   列表里有没有这个值，输出 yes / no
#   len <路径>        列表的长度
#   cli               工具清单里沙盒已给出可用性的命令行工具条数
cat > "$work/jsonq.py" <<'PY'
import json
import sys

body = json.load(sys.stdin)
cmd, args = sys.argv[1], sys.argv[2:]


def walk(path):
    v = body
    for key in path.split("."):
        if isinstance(v, list):
            v = [item.get(key) if isinstance(item, dict) else None for item in v]
        elif isinstance(v, dict):
            v = v.get(key)
        else:
            return None
    return v


if cmd == "get":
    v = walk(args[0])
    if isinstance(v, (dict, list)):
        print(json.dumps(v, ensure_ascii=False))
    else:
        print("<无>" if v is None else v)
elif cmd == "has":
    print("yes" if args[1] in walk(args[0]) else "no")
elif cmd == "len":
    print(len(walk(args[0])))
elif cmd == "cli":
    tools = body.get("tools") or []
    print(sum(1 for t in tools if t.get("kind") == "cli" and t.get("availability") is not None))
PY
# jsonq <子命令> [参数…]：拿最近一次请求的正文（$work/body）来问
jsonq() { python3 -I "$work/jsonq.py" "$@" < "$work/body"; }

# 组件地址。监听地址里的 0.0.0.0 与 [::] 是「所有网卡」，从本机访问换成 127.0.0.1。
local_addr() {
  case "$1" in
    0.0.0.0:*) printf '127.0.0.1:%s' "${1#0.0.0.0:}" ;;
    \[::\]:*) printf '127.0.0.1:%s' "${1#\[::\]:}" ;;
    *) printf '%s' "$1" ;;
  esac
}
api="http://$(local_addr "${LIUSHA_API_LISTEN_ADDR:-0.0.0.0:8580}")"
runner_url="${LIUSHA_RUNNER_URL:-http://127.0.0.1:8590}"
sandbox_url="${LIUSHA_SANDBOX_URL:-http://127.0.0.1:8591}"
proxy_addr="$(local_addr "${LIUSHA_PROXY_LISTEN_ADDR:-0.0.0.0:8588}")"

# 起服务时的环境：继承来的 LIUSHA_ 变量只留下文件开头说的六个地址覆盖，其余去掉。
keep=' LIUSHA_API_LISTEN_ADDR LIUSHA_PROXY_LISTEN_ADDR LIUSHA_RUNNER_LISTEN_ADDR LIUSHA_SANDBOX_LISTEN_ADDR LIUSHA_RUNNER_URL LIUSHA_SANDBOX_URL '
scrub=()
while IFS= read -r name; do
  case "$keep" in *" $name "*) ;; *) scrub+=(-u "$name") ;; esac
done < <(compgen -e | grep '^LIUSHA_' || true)

# fetch <地址> [curl 参数…]：发一次请求，状态码记在 status，正文存到 $work/body；连不上时状态码是 000。
# 单次请求给到一分钟：工具清单要现问沙盒，arm64 的包在 amd64 机器上经转译跑得慢
fetch() { status="$(curl -sS -m 60 -o "$work/body" -w '%{http_code}' "$@" 2>/dev/null || true)"; }

# ---- 检查 -----------------------------------------------------------------------------

phase=''; phase_no=0; cookie=''; old_cookie=''
pkgdir=''; data="$work/data"; password=''
pass=0; fail=0; last_ok=0
failed=()    # 失败项的说明
skipped=()   # 没跑的步骤与原因（不静默跳过）

# expect <名称> <检查函数> [参数…]：检查函数把它看到的情形打印出来，退出码 0 是通过；结论记在 last_ok
expect() {
  local name="$1"; shift
  local rc=0
  set +e
  "$@" > "$work/check.out" 2>&1 || rc=$?
  set -e
  if [ "$rc" -eq 0 ]; then
    pass=$((pass + 1)); last_ok=0
    echo "  ✓ ${name}：$(cat "$work/check.out")"
  else
    fail=$((fail + 1)); last_ok=1
    echo "  ✗ ${name}：$(cat "$work/check.out")"
    failed+=("${phase} · ${name}：$(cat "$work/check.out")")
  fi
}
last_ok() { [ "$last_ok" = 0 ]; }

c_layout() {
  local f
  for f in liusha config.yaml .env.example LICENSE THIRD_PARTY_NOTICES; do
    [ -f "$pkgdir/$f" ] || { echo "包里缺 $f"; return 1; }
  done
  [ -x "$pkgdir/liusha" ] || { echo "包里的 liusha 不可执行"; return 1; }
  echo "liusha、config.yaml、.env.example、LICENSE、THIRD_PARTY_NOTICES 都在"
}

c_version() {
  local got
  got="$("$pkgdir/liusha" version 2>&1)" || { echo "liusha version 跑不起来：$got"; return 1; }
  [ "$got" = "$1" ] || { echo "打印的是「${got}」，应为「$1」"; return 1; }
  echo "$got"
}

c_start() {
  local i pid code=0
  env ${scrub[@]+"${scrub[@]}"} "$pkgdir/liusha" serve -env-file "$pkgdir/.env" \
    > "$work/serve-$phase_no.out" 2> "$work/serve-$phase_no.err" &
  server_pid=$!
  for ((i = 1; i <= READY_SECONDS; i++)); do
    fetch "$api/healthz"
    [ "$status" = 200 ] && { echo "第 $i 秒就绪"; return 0; }
    sleep 1   # 顺带让 shell 回收已经退出的子进程，下一行才看得出它不在了
    kill -0 "$server_pid" 2>/dev/null && continue
    pid="$server_pid"; server_pid=''
    wait "$pid" 2>/dev/null || code=$?
    echo "程序自己退出了（退出码 ${code}），没有等到就绪"
    return 1
  done
  echo "等了 $READY_SECONDS 秒仍未就绪（健康检查回 ${status}）"
  return 1
}

c_stop() {
  local i pid="$1" code=0
  kill -TERM "$pid"
  for ((i = 1; i <= STOP_SECONDS; i++)); do
    sleep 1
    kill -0 "$pid" 2>/dev/null || break
  done
  if kill -0 "$pid" 2>/dev/null; then
    kill -KILL "$pid" 2>/dev/null || true
    echo "收到停止信号 $STOP_SECONDS 秒后仍在运行，已强杀"
    return 1
  fi
  wait "$pid" 2>/dev/null || code=$?
  [ "$code" = 0 ] || { echo "收到停止信号后以退出码 $code 结束"; return 1; }
  echo "收到停止信号后 $i 秒内正常退出（退出码 0）"
}

c_console() {
  fetch "$api/"
  [ "$status" = 200 ] || { echo "控制台首页回 $status"; return 1; }
  grep -q '<div id="root"' "$work/body" || { echo "首页里没有前端的挂载点"; return 1; }
  echo "首页 200，带着前端"
}

c_healthz() {
  fetch "$api/healthz"
  [ "$status" = 200 ] && [ "$(jsonq get ok)" = True ] || { echo "健康检查回 ${status}：$(head -c 200 "$work/body")"; return 1; }
  echo "健康检查 ok"
}

c_unauth() {
  fetch "$api/api/tasks"
  [ "$status" = 401 ] || { echo "未登录取任务清单回 ${status}，应为 401"; return 1; }
  echo "未登录取任务清单被拒（401）"
}

c_login() {
  fetch "$api/api/auth/login" -c "$cookie" -H 'Content-Type: application/json' \
    -d "{\"username\":\"admin\",\"password\":\"$password\"}"
  [ "$status" = 200 ] || { echo "登录回 ${status}：$(head -c 200 "$work/body")"; return 1; }
  echo "admin 登录成功"
}

c_api_version() {
  fetch "$api/api/version" -b "$cookie"
  [ "$status" = 200 ] || { echo "版本接口回 $status"; return 1; }
  [ "$(jsonq get version)" = "$1" ] || { echo "接口报的是「$(jsonq get version)」，应为「$1」"; return 1; }
  echo "$1"
}

c_scenarios() {
  local code
  fetch "$api/api/scenarios" -b "$cookie"
  [ "$status" = 200 ] || { echo "场景清单回 $status"; return 1; }
  for code in "$@"; do
    [ "$(jsonq has scenarios.code "$code")" = yes ] || { echo "场景清单里没有 ${code}：$(jsonq get scenarios.code)"; return 1; }
  done
  echo "共 $(jsonq len scenarios) 个场景：$(jsonq get scenarios.code)"
}

c_rules() {
  fetch "$api/api/approval-rules" -b "$cookie"
  [ "$status" = 200 ] || { echo "审批规则清单回 $status"; return 1; }
  [ "$(jsonq len rules)" -gt 0 ] || { echo "审批规则一条都没有"; return 1; }
  echo "出厂审批规则 $(jsonq len rules) 条"
}

c_tools() {
  # 可用性每次请求都现问沙盒：沙盒连不上时全部为空。
  fetch "$api/api/tools" -b "$cookie"
  [ "$status" = 200 ] || { echo "工具清单回 $status"; return 1; }
  [ "$(jsonq cli)" -gt 0 ] || { echo "工具清单里没有一条带可用性（沙盒没接上）"; return 1; }
  echo "工具清单 $(jsonq len tools) 条，沙盒已给出可用性的命令行工具 $(jsonq cli) 条"
}

c_proxy_status() {
  # 代理把自己的心跳写进 Redis，接口再读出来：在线即 api 与 proxy 两个进程都通到 Redis。
  local i state=''
  for ((i = 1; i <= 30; i++)); do
    fetch "$api/api/proxy" -b "$cookie"
    state="$(jsonq get state 2>/dev/null || printf '?')"
    [ "$state" = online ] && { echo "代理在线（状态经 Redis 一写一读）"; return 0; }
    sleep 1
  done
  echo "代理状态是「${state}」（接口回 ${status}）"
  return 1
}

c_components() {
  local i out=''
  for ((i = 1; i <= 30; i++)); do
    out="$(components_once)" && { echo "$out"; return 0; }
    sleep 1
  done
  echo "$out"
  return 1
}
components_once() {
  fetch "$runner_url/healthz"
  [ "$status" = 200 ] || { echo "runner 的健康检查回 $status"; return 1; }
  fetch "$sandbox_url/healthz"
  [ "$status" = 200 ] || { echo "沙盒的健康检查回 $status"; return 1; }
  echo "runner 与沙盒的健康检查都是 200"
}

c_proxy_port() {
  local i
  for ((i = 1; i <= 30; i++)); do
    fetch "http://$proxy_addr/"
    [ "$status" = 400 ] && { echo "代理在监听（指向代理自己的请求回 400）"; return 0; }
    sleep 1
  done
  echo "连代理回 ${status}，应为 400"
  return 1
}

seed_scenario() {
  fetch "$api/api/scenarios" -b "$cookie" -H 'Content-Type: application/json' \
    -d "{\"code\":\"$SCENARIO_CODE\",\"name\":\"升级冒烟用的场景\",\"description\":\"上一版建的，升级后应当还在\",\"body\":\"$SCENARIO_BODY\"}"
  [ "$status" = 201 ] || { echo "建场景回 ${status}：$(head -c 200 "$work/body")"; return 1; }
  echo "已建场景 $SCENARIO_CODE"
}

c_old_session() {
  fetch "$api/api/auth/me" -b "$old_cookie"
  [ "$status" = 200 ] && [ "$(jsonq get username)" = admin ] || { echo "带上升级前的会话回 ${status}：$(head -c 200 "$work/body")"; return 1; }
  echo "升级前的会话仍然有效"
}

c_scenario_body() {
  fetch "$api/api/scenarios" -b "$cookie"
  [ "$status" = 200 ] || { echo "场景清单回 $status"; return 1; }
  [ "$(jsonq has scenarios.body "$SCENARIO_BODY")" = yes ] || { echo "场景清单里找不到 $SCENARIO_CODE 升级前的正文"; return 1; }
  echo "场景 $SCENARIO_CODE 的正文一字未变"
}

# 装好之后核对一遍：$1 是应当报出的版本，其余是场景清单里应当有的编号
verify() {
  local ver="$1"; shift
  expect "程序版本" c_version "$ver"
  expect "控制台首页" c_console
  expect "健康检查" c_healthz
  expect "未登录时接口被拒" c_unauth
  expect "登录" c_login
  expect "接口报出的版本" c_api_version "$ver"
  expect "场景清单" c_scenarios "$@"
  expect "出厂审批规则" c_rules
  expect "沙盒给出了工具可用性" c_tools
  expect "代理状态" c_proxy_status
  expect "runner 与沙盒的健康检查" c_components
  expect "代理在监听" c_proxy_port
}

# ---- 准备 -----------------------------------------------------------------------------

hex() { od -An -N"$1" -tx1 /dev/urandom | tr -d ' \n'; }

# unpack <标签> <压缩包>：解到工作目录下，pkgdir 指向解出来的顶层目录
unpack() {
  local dir="$work/$1" top
  mkdir -p "$dir"
  tar -xzf "$2" -C "$dir"
  top="$(find "$dir" -mindepth 1 -maxdepth 1 -print | head -n 1)"
  [ -d "$top" ] && [ "$(find "$dir" -mindepth 1 -maxdepth 1 -print | wc -l | tr -d ' ')" = 1 ] \
    || { echo "压缩包里应当只有一个顶层目录：$2" >&2; exit 2; }
  pkgdir="$top"
}

# write_env <包目录>：照部署说明填 .env——包里的 .env.example 去掉要填的几项，再接上填好的值；数据目录用 $data
write_env() {
  local template
  template="$(grep -v -E '^#?(LIUSHA_SANDBOX_TOKEN|LIUSHA_LLM_ENCRYPTION_KEY|LIUSHA_ADMIN_INITIAL_PASSWORD|LIUSHA_POSTGRES_URL|LIUSHA_REDIS_URL|LIUSHA_DATA_DIR)=' "$1/.env.example" || true)"
  password="$(hex 16)"
  (
    umask 077
    printf '%s\n' "$template" \
      "LIUSHA_SANDBOX_TOKEN=$(hex 32)" \
      "LIUSHA_LLM_ENCRYPTION_KEY=$(hex 32)" \
      "LIUSHA_ADMIN_INITIAL_PASSWORD=$password" \
      "LIUSHA_POSTGRES_URL='$LIUSHA_SMOKE_POSTGRES_URL'" \
      "LIUSHA_REDIS_URL='$LIUSHA_SMOKE_REDIS_URL'" \
      "LIUSHA_DATA_DIR='$data'" > "$1/.env"
  )
}

diagnose() {
  local f
  echo
  echo "==== 失败现场（程序输出与日志的末尾）"
  # 标准输出就是日志（同一份也写在数据目录的 logs 下，不重复列）；标准错误留的是运行时自己的报错。
  for f in "$work"/serve-*.out "$work"/serve-*.err; do
    [ -s "$f" ] || continue
    echo "--- $f"
    tail -n 30 "$f" | cut -c1-400
  done
}

report() {
  local r
  echo
  echo "==== 冒烟结果（${mode}）：${pass} 项通过，${fail} 项失败"
  for r in ${failed[@]+"${failed[@]}"}; do
    echo "FAIL    $r"
  done
  for r in ${skipped[@]+"${skipped[@]}"}; do
    echo "skipped $r"
  done
}

# ---- 两种情形 -------------------------------------------------------------------------

if [ "$mode" = fresh ]; then
  phase='全新安装'; phase_no=1; cookie="$work/cookie-1"
  echo "==== 全新安装：$(basename "$new_pkg")（${new_ver}）"
  unpack package "$new_pkg"
  mkdir -p "$data"
  write_env "$pkgdir"
  expect "包的内容" c_layout
  if last_ok; then expect "启动" c_start; fi
  if last_ok; then
    verify "$new_ver" pentest ctf
    expect "正常停止" c_stop "$server_pid"
  fi
else
  phase='升级前'; phase_no=1; cookie="$work/cookie-1"
  echo "==== 升级前：上一版 $(basename "$prev_pkg")（${prev_ver}）从空库装起"
  unpack previous "$prev_pkg"
  mkdir -p "$data"
  write_env "$pkgdir"
  expect "上一版包的内容" c_layout
  if last_ok; then expect "上一版的版本" c_version "$prev_ver"; fi
  if last_ok; then expect "上一版启动" c_start; fi
  if last_ok; then
    expect "登录" c_login
    expect "建一个场景" seed_scenario
    expect "正常停止" c_stop "$server_pid"
  fi
  if [ "$fail" -gt 0 ]; then
    skipped+=("升级后：升级前有失败项，换上新包这一步没有跑")
  else
    old_cookie="$cookie"   # 升级前登录的那一个会话，换包之后拿它再试
    previous_dir="$pkgdir"
    phase='升级后'; phase_no=2; cookie="$work/cookie-2"
    echo
    echo "==== 升级后：换上新包 $(basename "$new_pkg")（${new_ver}），.env 与数据目录沿用"
    unpack package "$new_pkg"
    cp "$previous_dir/.env" "$pkgdir/.env"
    expect "新包的内容" c_layout
    if last_ok; then expect "启动（数据库迁移在这一步跑）" c_start; fi
    if last_ok; then
      verify "$new_ver" pentest ctf "$SCENARIO_CODE"
      expect "升级前登录的会话" c_old_session
      expect "升级前建的场景" c_scenario_body
      expect "正常停止" c_stop "$server_pid"
    fi
  fi
fi

report
if [ "$fail" -gt 0 ]; then
  diagnose
  exit 1
fi
echo
echo "发布包冒烟通过（${pass} 项）"
