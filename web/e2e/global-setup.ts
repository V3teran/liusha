/**
 * 端到端全局装配：起 cmd/fakemodel（统一假模型，真协议）与 liusha serve（测试库），完成
 * 首装引导并把七个角色的模型池配到假模型上，随后跑用例。进程随 Playwright 结束收尾。
 *
 * 前置（二选一）：
 *  - 本地：make dev-up（PG + Redis + 迁移）后设 E2E_PG_URL（scripts/dev/env.sh 拼的宿主侧连接串）
 *  - CI：services 起 postgres，E2E_PG_URL 指向它
 * 二进制：E2E_LIUSHA_BIN 指向已构建的 liusha（make build）；未设则跳过启动（连接已运行的
 * E2E_BASE_URL 栈，供反复调试单个用例）。
 *
 * 注意：本目录不进任何 tsconfig 的编译范围（`pnpm build` 不查它）；首次运行前安装依赖：
 * pnpm add -D @playwright/test @axe-core/playwright。
 */
import { execSync, spawn, type ChildProcess } from 'node:child_process'
import { closeSync, mkdirSync, openSync, writeFileSync } from 'node:fs'
import type { FullConfig } from '@playwright/test'

const BASE = process.env.E2E_BASE_URL ?? 'http://127.0.0.1:8680'
const ADMIN_PASSWORD = 'e2e-admin-pass'

const procs: ChildProcess[] = []
let baseURL = BASE
let adminUser = 'admin'

function waitFor(url: string, what: string, timeoutMs: number) {
  const deadline = Date.now() + timeoutMs
  return (async () => {
    while (Date.now() < deadline) {
      try {
        const res = await fetch(url)
        if (res.ok) return
      } catch {
        /* 未就绪，继续等 */
      }
      await new Promise((r) => setTimeout(r, 300))
    }
    throw new Error(`端到端前置超时：${what}`)
  })()
}

async function setup() {
  if (process.env.E2E_LIUSHA_BIN) {
    // 起假模型：每个角色一段应答（规划排一条 echo 动作并收尾；执行者跑命令；其余给文本）。
    const log = (name: string) => {
      mkdirSync('.playwright', { recursive: true })
      return openSync(`.playwright/${name}.log`, 'a')
    }
    // fakemodel 是独立开发工具（cmd/fakemodel，不进发布包）：先编译成独立二进制再起——
    // 不用 go run，它的子进程不随父进程退出，孤儿会占着端口让下一轮起不来。
    const fakemodelLog = log('fakemodel')
    // 编译产物放到 playwright 的 .playwright/（cwd 是 web/），spawn 用绝对路径避免 cwd 错位。
    const fakemodelBin = `${process.cwd()}/.playwright/fakemodel`
    execSync(`go build -o ${fakemodelBin} ./cmd/fakemodel`, {
      cwd: process.env.E2E_REPO_ROOT ?? '..',
      stdio: 'inherit',
    })
    const fakemodel = spawn(fakemodelBin, ['-listen', '127.0.0.1:8683'], {
      stdio: ['ignore', fakemodelLog, fakemodelLog],
    })
    procs.push(fakemodel)

    const serveLog = log('serve')
    const serveArgs = ['serve', '-config', process.env.E2E_CONFIG ?? 'e2e/config.yaml']
    if (process.env.E2E_ENV_FILE) serveArgs.push('-env-file', process.env.E2E_ENV_FILE)
    // 其余配置（postgres/redis/token/密钥/初始密码）全部经 LIUSHA_* 环境变量传入——
    // 不默认挂 -env-file：repo 根的 .env 是开发栈的，会把这里的测试覆盖顶掉。
    const serve = spawn(process.env.E2E_LIUSHA_BIN, serveArgs, {
      cwd: process.env.E2E_SERVE_CWD ?? '..',
      stdio: ['ignore', serveLog, serveLog],
    })
    procs.push(serve)
    await waitFor(`${BASE}/healthz`, 'liusha serve 就绪', 60_000)
  }

  // 首装引导 + 登录 + 按角色配模型（与 internal/systest 的装配同一口径）。
  const api = async (method: string, path: string, body?: unknown) => {
    const res = await fetch(`${baseURL}${path}`, {
      method,
      headers: { 'Content-Type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body),
    })
    return { res, json: (await res.json().catch(() => ({}))) as Record<string, unknown> }
  }

  // 首装没有端点：admin 由 serve 进程启动时按 LIUSHA_ADMIN_INITIAL_PASSWORD 建立（仅首启生效）。
  // 登录失败多半是库已装过且密码不同：改用 E2E_ADMIN_USER / E2E_ADMIN_PASSWORD 指向现成账号。
  await waitFor(`${baseURL}/healthz`, 'api 就绪', 30_000)
  adminUser = process.env.E2E_ADMIN_USER ?? 'admin'
  const adminPassword = process.env.E2E_ADMIN_PASSWORD ?? ADMIN_PASSWORD
  const login = await api('POST', '/api/auth/login', { username: adminUser, password: adminPassword })
  if (login.res.status !== 200) throw new Error(`登录失败: ${JSON.stringify(login.json)}`)
  const cookie = login.res.headers.get('set-cookie')?.split(';')[0] ?? ''

  // 换上收敛脚本（调用顺序确定：标题 → 规划排动作 → 执行者跑命令+汇报 → 规划收尾 →
  // 监察放行 → 沉淀/标题等余量）：与 internal/systest 冒烟同一口径。
  // go run 首次要编译：等控制接口就绪再换脚本。
  const fakemodelUp = async () => {
    try {
      const r = await fetch('http://127.0.0.1:8683/~llmtest/status')
      return r.ok
    } catch {
      return false
    }
  }
  const fmDeadline = Date.now() + 90_000
  while (!(await fakemodelUp())) {
    if (Date.now() > fmDeadline) throw new Error('端到端前置超时：fakemodel 就绪')
    await new Promise((r) => setTimeout(r, 300))
  }
  // 按角色换上脚本（角色脚本只从自己的队列取步，不依赖调用顺序）：与 internal/systest
  // 冒烟同一口径。执行者第一次跑命令、第二次汇报；规划者第一次排动作、第二次收尾；
  // 监察放行。assistant / compaction / distill 等未配角色的调用走全局兜底（一段文本）。
  const CLOSE = '{"should_continue":false,"reasoning":"动作已坐实，收尾"}'
  const REPORT = '{"status":"completed","summary":"echo 输出了 systest-run","observations":[{"category":"access","statement":"SYSTEST-ACTION-DONE echo 可用"}]}'
  const PASS = '{"reasoning":"端到端放行","objections":[]}'
  const perRole: Record<string, Array<{ kind: string; content?: string; name?: string; arguments?: string }>> = {
    // 首步是本来的剧本；后续给同样的收尾/汇报/放行——定期规划或复核再触发时任务总能收敛，
    // 不会因脚本用尽拿到解析不了的文本。
    planner: [
      { kind: 'reply', content: '{"should_continue":true,"actions":[{"instruction":"运行 echo systest-run 并把输出写进报告","complexity":"simple"}]}' },
      ...Array.from({ length: 50 }, () => ({ kind: 'reply', content: CLOSE })),
    ],
    executor: [
      { kind: 'tool_call', name: 'command_run', arguments: '{"command":"echo systest-run","timeout_seconds":10}' },
      ...Array.from({ length: 50 }, () => ({ kind: 'reply', content: REPORT })),
    ],
    monitor: Array.from({ length: 50 }, () => ({ kind: 'reply', content: PASS })),
  }
  for (const [role, steps] of Object.entries(perRole)) {
    const scripted = await fetch('http://127.0.0.1:8683/~llmtest/script', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ role, steps }),
    })
    if (!scripted.ok) throw new Error(`换 ${role} 脚本失败: ${await scripted.text()}`)
  }
  const global = await fetch('http://127.0.0.1:8683/~llmtest/script', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ steps: Array.from({ length: 200 }, () => ({ kind: 'reply', content: '端到端' })) }),
  })
  if (!global.ok) throw new Error(`换全局脚本失败: ${await global.text()}`)

  const roles = ['planner', 'executor', 'evaluator', 'monitor', 'assistant', 'compaction', 'distill']
  for (const role of roles) {
    const provider = `fake-${role}`
    const providerBody = {
      code: provider, type: 'openai_chat_completions',
      base_url: 'http://127.0.0.1:8683/' + role, default_model: 'fakemodel',
      api_key: 'llmtest-key', context_window: 200000, max_tokens: 4096,
      supports_tools: true, enabled: true, display_name: '端到端假模型·' + role,
    }
    // 上一轮留下的 provider 不推倒重来：POST 撞 409（已存在）就 PUT 覆盖（端到端库跨轮保留）。
    let created = await fetch(`${baseURL}/api/models/providers`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Cookie: cookie },
      body: JSON.stringify(providerBody),
    })
    if (created.status === 409) {
      created = await fetch(`${baseURL}/api/models/providers/${provider}`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json', Cookie: cookie },
        body: JSON.stringify(providerBody),
      })
    }
    if (!created.ok) throw new Error(`建 provider ${role}: ${await created.text()}`)
    const pooled = await fetch(`${baseURL}/api/models/pools/${role}`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json', Cookie: cookie },
      body: JSON.stringify({ members: [{ provider_code: provider, tier: 1 }] }),
    })
    if (!pooled.ok) throw new Error(`配池 ${role}: ${await pooled.text()}`)
  }

  // 供用例读取：管理员账号、密码、会话 Cookie。
  const dir = '.playwright'
  mkdirSync(dir, { recursive: true })
  writeFileSync(`${dir}/session.json`, JSON.stringify({ base: baseURL, user: adminUser, password: adminPassword, cookie }))
}

export default async function globalSetup(_config: FullConfig) {
  try {
    await setup()
  } catch (e) {
    // 装配失败也要收掉子进程，否则孤儿 serve 占着端口，下一次运行起不来。
    for (const p of procs) p.kill()
    throw e
  }
  return async () => {
    for (const p of procs) p.kill()
  }
}
