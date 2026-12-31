import { expect, test } from '@playwright/test'

// 收集测试时还未运行 globalSetup；只有实际执行用例的 worker 才需要会话。
let session: { base: string; user: string; password: string; cookie: string }
test.beforeAll(() => {
  const value = process.env.LIUSHA_E2E_SESSION
  if (!value) throw new Error('端到端测试未取得本轮登录会话')
  session = JSON.parse(value)
  delete process.env.LIUSHA_E2E_SESSION
})

async function api(path: string, init?: RequestInit): Promise<Response> {
  return fetch(`${session.base}${path}`, {
    ...init,
    headers: { ...(init?.headers ?? {}), Cookie: session.cookie },
  })
}

test('登录：表单校验、错误提示与成功落到会话列表', async ({ page }) => {
  await page.goto('/login')
  // 空表单给中文校验提示（不发请求）
  await page.getByRole('button', { name: '登录' }).click()
  await expect(page.getByText('请填写用户名和密码')).toBeVisible()

  // 错误密码给中文提示
  await page.locator('#login-username').fill(session.user)
  await page.locator('#login-password').fill('wrong-pass')
  await page.getByRole('button', { name: '登录' }).click()
  await expect(page.getByText(/用户名或密码错误|用户名或密码不正确|登录失败/)).toBeVisible()

  // 正确密码落到会话列表
  await page.locator('#login-password').fill(session.password)
  await page.getByRole('button', { name: '登录' }).click()
  await expect(page).toHaveURL(/\/conversations/)
})

test('模型改名后从侧栏回到会话，候选和缺省立即同步', async ({ page }) => {
  await page.context().addCookies([{ name: 'liusha_session', value: session.cookie.replace(/^liusha_session=/, ''), url: session.base }])
  await page.goto('/conversations/direct')
  const selector = page.getByRole('combobox', { name: '助手的模型' })
  const original = '端到端假模型·assistant'
  const renamed = `${original}·已改名`
  const checkName = async (name: string) => {
    await expect(selector.locator('option[value="fake-assistant"]')).toHaveText(name)
    await expect(selector.locator('option[value=""]')).toHaveText(`跟随缺省（${name}）`)
  }
  const rename = async (from: string, to: string) => {
    await page.getByRole('link', { name: '模型', exact: true }).click()
    const providers = page.getByRole('region', { name: '对话模型' })
    await providers.getByText(from, { exact: true }).click()
    await providers.getByPlaceholder('主力模型').fill(to)
    await providers.getByRole('button', { name: '保存', exact: true }).click()
    await expect(providers.getByText(to, { exact: true })).toBeVisible()
  }
  await checkName(original)
  await rename(original, renamed)
  try {
    // 整页跳转会重建缓存，必须和用户一样在同一页内切换。
    await page.getByRole('link', { name: '工作群', exact: true }).click()
    await checkName(renamed)
  } finally {
    await rename(renamed, original)
  }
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
  await page.context().addCookies([{ name: 'liusha_session', value: session.cookie.replace(/^liusha_session=/, ''), domain: '127.0.0.1', path: '/' }])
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
  await page.context().addCookies([{ name: 'liusha_session', value: session.cookie.replace(/^liusha_session=/, ''), domain: '127.0.0.1', path: '/' }])

  // 经 API 下发一批（UI 下发弹层另有交互测试），打开对应会话看时间线。
  const res = await api('/api/tasks', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ title: '端到端冒烟', briefs: ['对 127.0.0.1 做一次最小连通性确认并汇报'], cron: '' }),
  })
  expect(res.status).toBe(201)
  const body = (await res.json()) as { assignment_id: string }
  expect(body.assignment_id).toBeTruthy()

  // 按批次编号定位本批任务（库里可能有前几轮留下的同名任务，搜索第一项不可靠）。
  const taskOfBatch = async () => {
    const r = await api('/api/tasks?search=' + encodeURIComponent('端到端冒烟'))
    const b = (await r.json()) as { items: Array<{ assignment_id: string; status: string; conversation_id: string }> }
    return b.items.find((t) => t.assignment_id === body.assignment_id)
  }

  // 任务完成（假模型让全链路收敛），时间线上有「任务完成」节点。
  await expect
    .poll(async () => (await taskOfBatch())?.status, {
      timeout: 180_000,
      intervals: [2_000, 5_000, 10_000],
    })
    .toBe('completed')

  const mine = await taskOfBatch()
  const convID = mine?.conversation_id
  expect(convID).toBeTruthy()

  // 时间线的完成节点在「结果与结局」视图里（缺省视图是「全部」，直接可见）；
  // 节点文案照 API 契约写「任务完成」，这里断言状态徽章与节点至少出现其一。
  await page.goto(`/conversations/direct?conversation=${convID}`)
  await expect(
    page.getByText(/任务完成|已收敛|已完成/).first(),
  ).toBeVisible({ timeout: 60_000 })
})
