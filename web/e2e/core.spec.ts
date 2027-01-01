import { expect, test } from './fixtures'
import { checkAnnouncement, checkFiles, checkHistory } from './completed'
import { AxeBuilder } from '@axe-core/playwright'
import { NAV_GROUPS } from '../src/layout/navigation'

test.describe('匿名访问', () => {
  test.use({ anonymous: true })

  test('登录：表单校验、错误提示与成功落到会话列表', async ({ page, session }) => {
    await page.goto('/login')
    await expect(page.getByLabel('用户名')).toBeVisible()
    const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa']).analyze()
    expect(violations.map((v) => v.id)).toEqual([])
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
    await page.getByRole('button', { name: `账号 ${session.user}` }).click()
    await page.getByRole('menuitem', { name: '退出登录' }).click()
    await expect(page).toHaveURL(/\/login$/)
    expect((await page.request.get('/api/auth/me')).status()).toBe(401)
  })
})

test('模型改名后从侧栏回到会话，候选和缺省立即同步', async ({ page }) => {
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
    const field = providers.getByPlaceholder('主力模型')
    await field.fill(to)
    let release!: () => void
    const hold = new Promise<void>((resolve) => { release = resolve })
    const path = '/api/models/providers/fake-assistant'
    const started = page.waitForRequest((r) => r.method() === 'PUT' && r.url().endsWith(path))
    await page.route(path, async (route) => {
      await hold
      await route.continue()
    }, { times: 1 })
    try {
      await providers.getByRole('button', { name: '保存', exact: true }).click()
      await started
      await expect(field).toBeDisabled()
      await page.keyboard.press('Escape')
      await expect(field).toHaveValue(to)
    } finally {
      release()
    }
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

test('普通会话：保存思考深度、拒绝非法值、重复保存不多记审计', async ({ page }) => {
  const created = await page.request.post('/api/conversations', { data: { brief: '你好', ask_only: true, scenario: '' } })
  expect(created.status()).toBe(200)
  const { conversation_id: id, task_id: task } = await created.json()
  expect(id).toBeTruthy()
  expect(task).toBeFalsy()
  const path = `/api/conversations/${id}`
  const choice = `${path}/assistant-model`
  try {
    await page.goto(`/conversations/direct?conversation=${id}`)
    const effort = page.getByRole('combobox', { name: '助手的思考深度' })
    await expect(effort).toHaveValue('')
    const saved = page.waitForResponse((r) => r.request().method() === 'PUT' && r.url().endsWith(choice))
    await effort.selectOption('high')
    expect((await saved).status()).toBe(200)
    const update = (value: string) => page.request.put(choice, { data: { assistant_reasoning_effort: value } })
    expect((await update('high')).status()).toBe(200)
    expect((await update('invalid')).status()).toBe(400)
    const detail = await page.request.get(path)
    expect(await detail.json()).toMatchObject({ assistant_reasoning_effort: 'high' })
    await page.reload()
    await expect(effort).toHaveValue('high')
    const log = await page.request.get('/api/audit?action=conversation.assistant_model_set')
    const events = (await log.json()).items.filter((item: { target_id: string }) => item.target_id === id)
    expect(events).toHaveLength(1)
    expect(events[0].metadata.changes.assistant_reasoning_effort).toEqual({ from: '', to: 'high' })
    await expect.poll(async () => {
      const history = await page.request.get(`${path}/messages`)
      const { messages } = await history.json()
      return messages.some((m: { role: string; content: string }) => m.role === 'assistant' && m.content === '端到端')
    }).toBe(true)
    // 调用记录异步入库；只看这份会话，不借用别的用例留下的行。
    const scope = `conversation=${id}&role=assistant`
    await expect.poll(async () => {
      const calls = await page.request.get(`/api/model-calls?${scope}`)
      return (await calls.json()).items.length
    }).toBeGreaterThan(0)
    await page.goto(`/model-calls?${scope}`)
    await page.getByLabel(/^查看调用详情 #/).first().click()
    const call = page.getByRole('dialog', { name: '模型调用详情' })
    await expect(call).toContainText('返回结果')
    await expect(call).toContainText('端到端')
    await page.keyboard.press('Escape')
    await expect(call).toBeHidden()
    await expect(page).toHaveURL((url) => url.searchParams.get('conversation') === id && !url.searchParams.has('selected'))
  } finally {
    expect((await page.request.delete(path)).status()).toBe(200)
  }
  expect((await page.request.get(path)).status()).toBe(404)
  expect((await page.request.put(choice, { data: {} })).status()).toBe(404)
})

test('知识库：录入、重复冲突、编辑和删除与详情一致', async ({ page }) => {
  await page.goto('/corpus')
  await page.getByRole('button', { name: '录入', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '录入知识' })
  const submit = dialog.getByRole('button', { name: '录入', exact: true })
  const title = `测试笔记 ${crypto.randomUUID()}`
  const content = `会议记录：${title}`
  await expect(submit).toBeDisabled()
  await dialog.getByLabel('正文').fill(content)
  await dialog.getByLabel('标题').fill('甲'.repeat(81))
  await expect(submit).toBeDisabled()
  await dialog.getByLabel('标题').fill(title)
  const created = page.waitForResponse((r) => r.request().method() === 'POST' && r.url().endsWith('/api/corpus'))
  await submit.click()
  const res = await created
  expect(res.status()).toBe(201)
  const { id } = await res.json()
  expect(id).toBeTruthy()
  const path = `/api/corpus/${id}`
  const drawer = page.getByRole('dialog', { name: title })
  try {
    await expect(drawer).toContainText(content)
    const duplicate = await page.request.post('/api/corpus', { data: { title, content } })
    expect(duplicate.status()).toBe(409)
    expect(await duplicate.json()).toMatchObject({ existing_id: id })
    await drawer.getByRole('button', { name: '编辑' }).click()
    await drawer.getByLabel('正文').fill('修订后的记录')
    await drawer.getByRole('button', { name: '保存' }).click()
    await expect(drawer.getByRole('button', { name: '编辑' })).toBeVisible()
    expect((await page.request.patch(path, { data: { unknown: true } })).status()).toBe(400)
    const detail = await page.request.get(path)
    expect(await detail.json()).toMatchObject({ entry: { title, content: '修订后的记录' } })
    await drawer.getByRole('button', { name: '删除' }).click()
    const deleted = page.waitForResponse((r) => r.request().method() === 'DELETE' && r.url().endsWith(path))
    await page.getByRole('button', { name: '确认删除' }).click()
    expect((await deleted).status()).toBe(204)
    await expect(page.getByRole('alertdialog')).toHaveCount(0)
    await expect(drawer).toBeHidden()
    expect((await page.request.get(path)).status()).toBe(404)
  } finally {
    if ((await page.request.get(path)).ok()) await page.request.delete(path)
  }
})

test('知识库：Markdown 预览不入库，确认后能检索，重复预览标记跳过', async ({ page }) => {
  await page.goto('/corpus')
  const title = `会议纪要${crypto.randomUUID().replaceAll('-', '')}`
  const dialog = page.getByRole('dialog', { name: '导入 Markdown' })
  const preview = async () => {
    await page.getByRole('button', { name: '导入', exact: true }).click()
    await dialog.getByLabel('文件').setInputFiles({
      name: 'notes.md', mimeType: 'text/markdown', buffer: Buffer.from(`# ${title}\n\n例会时间是周三下午。${title}`),
    })
    await dialog.getByRole('button', { name: '预览' }).click()
    await expect(dialog.getByRole('region', { name: '切分结果' })).toContainText(title)
  }
  const matches = async () => {
    const res = await page.request.get('/api/corpus', { params: { search: title } })
    expect(res.status()).toBe(200)
    return (await res.json()).items.filter((item: { title: string }) => item.title === title)
  }
  try {
    await preview()
    expect(await matches()).toHaveLength(0)
    await dialog.getByRole('button', { name: '导入 1 条' }).click()
    await expect(page.getByText(/导入完成：新增 1 条/)).toBeVisible()
    expect(await matches()).toHaveLength(1)
    await page.getByRole('tab', { name: '检索测试' }).click()
    await page.getByLabel('查询', { exact: true }).fill(title)
    await page.getByRole('button', { name: '检索', exact: true }).click()
    await expect(page.getByLabel(`查看知识：${title}`)).toBeVisible()
    await preview()
    await expect(dialog.getByRole('button', { name: '导入 0 条' })).toBeDisabled()
    await expect(dialog.getByText('跳过', { exact: true })).toBeVisible()
  } finally {
    for (const entry of await matches()) expect((await page.request.delete(`/api/corpus/${entry.id}`)).status()).toBe(204)
  }
})

test('服务器日志：首读途中暂停仍显示本次快照，恢复后从原游标续读', async ({ page }) => {
  let release!: () => void
  const hold = new Promise<void>((resolve) => { release = resolve })
  const logs = (url: URL) => url.pathname === '/api/logs'
  await page.route(logs, async (route) => {
    await hold
    await route.continue()
  }, { times: 1 })
  const processes = page.waitForResponse((r) => new URL(r.url()).pathname === '/api/logs/processes' && r.status() === 200)
  const started = page.waitForRequest((r) => logs(new URL(r.url())))
  const loaded = page.waitForResponse((r) => logs(new URL(r.url())))
  const live = page.getByRole('button', { name: '实时跟随中', pressed: true })
  try {
    await page.goto('/logs')
    await started
    await live.click()
  } finally {
    release()
  }
  await processes
  const res = await loaded
  expect(res.status()).toBe(200)
  const { entries } = await res.json()
  expect(entries.length).toBeGreaterThan(0)
  await expect(page.getByRole('search', { name: '日志筛选' })).toContainText(`共 ${entries.length} 条`)
  const next = page.waitForRequest((r) => logs(new URL(r.url())))
  await page.getByRole('button', { name: '已暂停', pressed: false }).click()
  await expect(live).toBeVisible()
  expect(new URL((await next).url()).searchParams.has('cursor')).toBe(true)
})

test('约束页：列表读取失败可重试，编辑保留开关状态，删除后不再显示', async ({ page }) => {
  const path = '/api/constraints'
  await page.route(path, (route) => route.fulfill({ status: 503, json: { error: '列表暂不可用' } }))
  await page.goto('/constraints')
  await expect(page.getByText('列表暂不可用')).toBeVisible()
  await page.unroute(path)
  await page.getByRole('button', { name: '重试' }).click()
  await page.getByRole('button', { name: '新建' }).click()
  const body = `记录请使用中文 ${crypto.randomUUID()}`
  const save = page.getByRole('button', { name: '保存', exact: true })
  await expect(save).toBeDisabled()
  await page.getByLabel('新的通用约束').fill(body)
  const created = page.waitForResponse((r) => r.request().method() === 'POST' && r.url().endsWith(path))
  await save.click()
  const res = await created
  expect(res.status()).toBe(201)
  const { constraint: { code, id } } = await res.json()
  expect(id).toBeTruthy()
  const row = page.getByRole('article', { name: `通用约束 ${code}`, exact: true })
  const read = async () => {
    const res = await page.request.get(path)
    expect(res.status()).toBe(200)
    return (await res.json()).constraints.find((item: { id: string }) => item.id === id)
  }
  try {
    await row.getByLabel(`停用 ${code}`).click()
    await expect(row.getByLabel(`启用 ${code}`)).toBeVisible()
    await row.getByRole('button', { name: '编辑' }).click()
    await page.getByLabel(`编辑 ${code}`).fill(`${body}。`)
    await save.click()
    await expect(row).toContainText(`${body}。`)
    expect(await read()).toMatchObject({ enabled: false, body: `${body}。` })
    await row.getByRole('button', { name: '删除' }).click()
    // 确认弹层会暂时隐藏背景的可访问角色。等删除回执和弹层卸载，才能判断行是否真的消失。
    const confirm = page.getByRole('alertdialog')
    const deleted = page.waitForResponse((r) => r.request().method() === 'DELETE' && r.url().endsWith(`${path}/${id}`))
    await confirm.getByRole('button', { name: '确认删除' }).click()
    expect((await deleted).status()).toBe(200)
    await expect(confirm).toHaveCount(0)
    await expect(row).toHaveCount(0)
    expect(await read()).toBeUndefined()
  } finally {
    if (await read()) await page.request.delete(`${path}/${id}`)
  }
})

test('各导航页、会话来源和 404：标题、运行错误、横向溢出和 WCAG 2 AA', async ({ page }) => {
  const errors: string[] = []
  const badResponses: string[] = []
  page.on('pageerror', (e) => errors.push(`pageerror: ${e.message}`))
  page.on('console', (m) => {
    if (m.type() === 'error') errors.push(`console.error: ${m.text()}`)
  })
  page.on('response', (r) => {
    if (r.status() >= 400) badResponses.push(`${r.status()} ${r.url()}`)
  })

  // 地址先于懒加载页面变化。等标题和本页字体就绪，避免下一次导航取消尚未完成的字体请求。
  const waitForPage = async (label: string) => {
    await expect(page.getByRole('heading', { level: 1, name: label, exact: true })).toBeVisible()
    await expect(page).toHaveTitle(`${label} · liusha`)
    await page.evaluate(async () => { await document.fonts.ready })
  }
  for (const index of ['/', '/conversations']) {
    await page.goto(index)
    await expect(page).toHaveURL(/\/conversations\/direct(?:\?|$)/)
    await waitForPage('工作群')
  }
  const routes = [
    ...NAV_GROUPS.flatMap((group) => group.items),
    { to: '/conversations/proxy', label: '工作群' },
    { to: '/missing-ui-route', label: '页面不存在' },
  ]
  for (const { to, label } of routes) {
    await test.step(to, async () => {
      await page.goto(to)
      await waitForPage(label)
      const results = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa']).analyze()
      for (const v of results.violations) errors.push(`${to} ${v.id}(${v.impact}): ${v.nodes.length} 处`)
      const overflow = await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth + 1)
      if (overflow) errors.push(`横向溢出: ${to}`)
    })
  }
  expect(errors, errors.join('\n')).toEqual([])
  expect(badResponses, badResponses.join('\n')).toEqual([])
})

test('下发任务到时间线：任务卡出现并推进到完成（真实全链路 + 假模型）', async ({ page }) => {

  // 经 API 下发一批（UI 下发弹层另有交互测试），打开对应会话看时间线。
  const res = await page.request.post('/api/tasks', {
    data: { title: '端到端冒烟', briefs: ['对 127.0.0.1 做一次最小连通性确认并汇报'], cron: '' },
  })
  expect(res.status()).toBe(201)
  const body = (await res.json()) as { assignment_id: string }
  expect(body.assignment_id).toBeTruthy()

  // 按批次编号定位本批任务（库里可能有前几轮留下的同名任务，搜索第一项不可靠）。
  const taskOfBatch = async () => {
    const r = await page.request.get('/api/tasks?search=' + encodeURIComponent('端到端冒烟'))
    const b = (await r.json()) as { items: Array<{ id: string; assignment_id: string; status: string; conversation_id: string }> }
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
  if (!mine?.conversation_id || !mine.id) throw new Error('已结束的记录缺少会话或任务编号')
  const convID = mine.conversation_id
  try {
    // 列表状态徽章不能代替时间线上实际落下的完成节点。
    await page.goto(`/conversations/direct?conversation=${convID}`)
    await expect(page.getByRole('status').getByText('任务完成', { exact: true })).toBeVisible({ timeout: 60_000 })
    await test.step('核对历史和结算', () => checkHistory(page, mine.id))
    await test.step('公告和版本冲突', () => checkAnnouncement(page, convID))
    await test.step('工作区草稿、下载与只读预览', () => checkFiles(page, body.assignment_id, mine.id))
  } finally {
    expect((await page.request.delete(`/api/conversations/${convID}`)).status()).toBe(200)
  }
})
