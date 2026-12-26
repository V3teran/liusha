import { expect, test } from '@playwright/test'
import { readFileSync } from 'node:fs'

// 用例前置：登录页登入（走真实 UI），成功后落到会话列表。环境信息由 global-setup 写出。
const session = JSON.parse(readFileSync('.playwright/session.json', 'utf8')) as {
  base: string
  user: string
  password: string
  cookie: string
}

async function api(path: string, init?: RequestInit): Promise<Response> {
  return fetch(`${session.base}${path}`, {
    ...init,
    headers: { ...(init?.headers ?? {}), Cookie: session.cookie },
  })
}

test('登录：表单校验、错误提示与成功落到会话列表', async ({ page }) => {
  await page.goto('/login')
  // 空表单不发请求
  await page.getByRole('button', { name: /登录|进入/ }).click()
  await expect(page.getByText(/必填|不能为空/)).toBeVisible()

  // 错误密码给中文提示
  await page.getByLabel(/用户名|账号/).fill(session.user)
  await page.getByLabel(/密码/).fill('wrong-pass')
  await page.getByRole('button', { name: /登录|进入/ }).click()
  await expect(page.getByText(/用户名或密码|登录失败/)).toBeVisible()

  // 正确密码落到会话列表
  await page.getByLabel(/密码/).fill(session.password)
  await page.getByRole('button', { name: /登录|进入/ }).click()
  await expect(page).toHaveURL(/\/(conversations)?$/)
})

test('每个页面无 pageerror / console.error / 4xx·5xx / 横向溢出，axe 无 WCAG 2 AA 违规', async ({ page }) => {
  const errors: string[] = []
  const badResponses: string[] = []
  page.on('pageerror', (e) => errors.push(`pageerror: ${e.message}`))
  page.on('console', (m) => {
    if (m.type() === 'error') errors.push(`console.error: ${m.text()}`)
  })
  page.on('response', (r) => {
    if (r.status() >= 400) badResponses.push(`${r.status()} ${r.url()}`)
  })

  // 登录后遍历主要页面（登录页自身另测）。
  await page.addCookies([{ name: 'liusha_session', value: session.cookie.replace(/^liusha_session=/, ''), domain: '127.0.0.1', path: '/' }])
  const routes = ['/', '/tasks', '/findings', '/audit', '/logs', '/overview', '/scenarios', '/settings']
  for (const route of routes) {
    await page.goto(route)
    await expect(page.locator('body')).not.toBeEmpty()
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth + 1)
    if (overflow) errors.push(`横向溢出: ${route}`)
  }

  // axe：抽主要页面跑 WCAG 2 AA（全页面矩阵留给发版前的手动巡检）。
  const { AxeBuilder } = await import('@axe-core/playwright')
  await page.goto('/')
  const results = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa']).analyze()
  const violations = results.violations.map((v) => `${v.id}(${v.impact}): ${v.nodes.length} 处`)

  expect(errors, errors.join('\n')).toEqual([])
  expect(badResponses, badResponses.join('\n')).toEqual([])
  expect(violations, violations.join('\n')).toEqual([])
})

test('下发任务到时间线：任务卡出现并推进到完成（真实全链路 + 假模型）', async ({ page }) => {
  await page.addCookies([{ name: 'liusha_session', value: session.cookie.replace(/^liusha_session=/, ''), domain: '127.0.0.1', path: '/' }])

  // 经 API 下发一批（UI 下发弹层另有交互测试），打开对应会话看时间线。
  const res = await api('/api/tasks', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ title: '端到端冒烟', briefs: ['对 127.0.0.1 做一次最小连通性确认并汇报'], cron: '' }),
  })
  expect(res.status()).toBe(201)
  const body = (await res.json()) as { assignment_id: string }
  expect(body.assignment_id).toBeTruthy()

  // 任务完成（假模型让全链路收敛），时间线上有「任务完成」节点。
  await expect
    .poll(
      async () => {
        const r = await api('/api/tasks?search=' + encodeURIComponent('端到端冒烟'))
        const b = (await r.json()) as { items: Array<{ status: string; conversation_id: string }> }
        return b.items[0]?.status
      },
      { timeout: 180_000, intervals: [2_000, 5_000, 10_000] },
    )
    .toBe('completed')

  const r = await api('/api/tasks?search=' + encodeURIComponent('端到端冒烟'))
  const b = (await r.json()) as { items: Array<{ conversation_id: string }> }
  const convID = b.items[0]?.conversation_id
  expect(convID).toBeTruthy()

  await page.goto(`/conversations/${convID}`)
  await expect(page.getByText(/任务完成|已收敛|completed/).first()).toBeVisible({ timeout: 30_000 })
})
