// 全局装配会修改模型池，只能连接隔离的测试栈。相对路径统一在启动 Playwright 的目录解析。
import { execFileSync, spawn, type ChildProcess } from 'node:child_process'
import { closeSync, mkdirSync, openSync } from 'node:fs'
import { resolve } from 'node:path'
import type { FullConfig } from '@playwright/test'

const procs: ChildProcess[] = []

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

async function start(name: string, binary: string, args: string[], cwd: string) {
  const log = openSync(`.playwright/${name}.log`, 'a')
  try {
    const proc = spawn(binary, args, { cwd, stdio: ['ignore', log, log] })
    procs.push(proc)
    await new Promise<void>((resolve, reject) => {
      proc.once('spawn', resolve)
      proc.once('error', reject)
    })
  } finally {
    closeSync(log)
  }
}

async function setup(baseURL: string) {
  const adminUser = process.env.LIUSHA_E2E_LOGIN_USER ?? 'admin'
  const adminPassword = process.env.LIUSHA_E2E_LOGIN_PASSWORD || process.env.LIUSHA_ADMIN_INITIAL_PASSWORD
  if (!adminPassword) throw new Error('请提供隔离测试栈的管理员密码，见 web/e2e/README.md')
  if (process.env.LIUSHA_E2E_BIN) {
    const repo = resolve(process.env.LIUSHA_E2E_REPO_ROOT ?? '..')
    mkdirSync('.playwright', { recursive: true })
    // 直接持有编译后的进程，避免结束 go run 时留下仍占端口的子进程。
    const fake = resolve('.playwright/fakemodel')
    execFileSync('go', ['build', '-o', fake, './cmd/fakemodel'], { cwd: repo, stdio: 'inherit' })
    await start('fakemodel', fake, ['-listen', '127.0.0.1:8683'], repo)

    const args = ['serve', '-config', resolve(process.env.LIUSHA_E2E_CONFIG ?? 'e2e/config.yaml')]
    if (process.env.LIUSHA_E2E_ENV_FILE) args.push('-env-file', resolve(process.env.LIUSHA_E2E_ENV_FILE))
    await start('serve', resolve(process.env.LIUSHA_E2E_BIN), args, resolve(process.env.LIUSHA_E2E_SERVE_CWD ?? repo))
  }

  // API 启动时已建好管理员，测试只登录并配置独立测试库的模型池。
  const api = async (method: string, path: string, body?: unknown) => {
    const res = await fetch(`${baseURL}${path}`, {
      method,
      headers: { 'Content-Type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body),
    })
    return { res, json: (await res.json().catch(() => ({}))) as Record<string, unknown> }
  }

  await waitFor(`${baseURL}/healthz`, 'API 就绪', 60_000)
  const login = await api('POST', '/api/auth/login', { username: adminUser, password: adminPassword })
  if (login.res.status !== 200) throw new Error(`登录失败: ${JSON.stringify(login.json)}`)
  const cookie = login.res.headers.get('set-cookie')?.split(';')[0] ?? ''

  if (!cookie) throw new Error('测试登录未返回会话 Cookie')
  await waitFor('http://127.0.0.1:8683/~llmtest/status', '假模型就绪', 90_000)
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

  // Playwright 在全局装配完成后启动 worker。只传本轮会话，避免凭据落盘或复用上次的登录状态。
  process.env.LIUSHA_E2E_SESSION = JSON.stringify({ base: baseURL, user: adminUser, password: adminPassword, cookie })
}

export default async function globalSetup(config: FullConfig) {
  const baseURL = config.projects[0].use.baseURL
  if (!baseURL || new URL(baseURL).hostname !== '127.0.0.1') {
    throw new Error('浏览器测试仅允许使用 127.0.0.1 的隔离测试栈')
  }
  try {
    await setup(baseURL)
  } catch (e) {
    // 装配失败也要收掉子进程，否则孤儿 serve 占着端口，下一次运行起不来。
    for (const p of procs) p.kill()
    throw e
  }
  return async () => {
    delete process.env.LIUSHA_E2E_SESSION
    for (const p of procs) p.kill()
  }
}
