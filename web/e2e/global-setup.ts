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
import { spawn, type ChildProcess } from 'node:child_process'
import { mkdirSync, writeFileSync } from 'node:fs'
import { define, globalSetupTeardown } from '@playwright/test'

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
    const fakemodel = spawn(process.env.E2E_LIUSHA_BIN, ['fakemodel', '--listen', '127.0.0.1:8683'], {
      stdio: 'inherit',
    })
    procs.push(fakemodel)

    const serve = spawn(
      process.env.E2E_LIUSHA_BIN,
      [
        'serve',
        '-config', process.env.E2E_CONFIG ?? 'web/e2e/config.yaml',
        '-env-file', process.env.E2E_ENV_FILE ?? '.env',
      ],
      { stdio: 'inherit' },
    )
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

  const install = await api('POST', '/api/auth/install', {
    username: 'admin', password: ADMIN_PASSWORD,
  })
  if (install.res.status === 409) {
    // 已装过（重复调试）：直接登录。
    adminUser = 'admin'
  }
  await waitFor(`${baseURL}/healthz`, 'api 就绪', 30_000)
  const login = await api('POST', '/api/auth/login', { username: adminUser, password: ADMIN_PASSWORD })
  if (login.res.status !== 200) throw new Error(`登录失败: ${JSON.stringify(login.json)}`)
  const cookie = login.res.headers.get('set-cookie')?.split(';')[0] ?? ''

  const roles = ['planner', 'executor', 'evaluator', 'monitor', 'assistant', 'compaction', 'distill']
  for (const role of roles) {
    const provider = `fake-${role}`
    const created = await fetch(`${baseURL}/api/models/providers`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Cookie: cookie },
      body: JSON.stringify({
        code: provider, type: 'openai_chat_completions',
        base_url: 'http://127.0.0.1:8683/' + role, default_model: 'fakemodel',
        api_key: 'e2e-key', context_window: 200000, max_tokens: 4096,
        supports_tools: true, enabled: true, display_name: '端到端假模型·' + role,
      }),
    })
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
  writeFileSync(`${dir}/session.json`, JSON.stringify({ base: baseURL, user: adminUser, password: ADMIN_PASSWORD, cookie }))
}

export default define(async () => {
  const ready = setup()
  return {
    async teardown() {
      for (const p of procs) p.kill()
      void ready
      void globalSetupTeardown
    },
  }
})
