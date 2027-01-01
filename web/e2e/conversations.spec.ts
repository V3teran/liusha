import type { Page } from '@playwright/test'
import { test, expect } from './fixtures'

const api = '/api/conversations'
const ask = { ask_only: true, scenario: '' }
const answer = { role: 'assistant', kind: 'message', content: '端到端' }
type Conversation = { id: string; title: string }
type Attachment = { name: string; size: number; path: string }

async function history(page: Page, id: string, after = 0) {
  const res = await page.request.get(`${api}/${id}/messages`, { params: { after_seq: after } })
  expect(res.status()).toBe(200)
  return (await res.json()).messages
}

async function checkDetail(page: Page, { id, title }: Conversation) {
  const res = await page.request.get(`${api}/${id}`)
  expect(res.status()).toBe(200)
  expect(await res.json()).toMatchObject({ id, title, task_id: '', scenario: '' })
}

// 只按本次创建回执清理，不按标题批量删除。附件传到已有会话，删除时会一并清理暂存文件。
async function withConversations(page: Page, count: number, run: (rows: Conversation[], keyword: string) => Promise<void>) {
  const keyword = `例会${crypto.randomUUID().replaceAll('-', '')}`
  const rows: Conversation[] = []
  try {
    for (let i = 0; i < count; i++) {
      const title = `${keyword}-${i + 1}`
      const res = await page.request.post(api, { data: { brief: title, ...ask } })
      expect(res.status()).toBe(200)
      const { conversation_id: id, task_id } = await res.json()
      expect(id).toBeTruthy()
      rows.push({ id, title })
      expect(task_id).toBe('')
    }
    // 回答也会改变排序；先等全部落库，再看分页。
    await Promise.all(rows.map(({ id, title }) => expect.poll(() => history(page, id)).toMatchObject([
      { role: 'user', kind: 'message', content: title, metadata: { ask_only: true } }, answer,
    ])))
    await page.goto(`/conversations/direct?conversation=${rows[0].id}`)
    await run(rows, keyword)
  } finally {
    const deleted = await Promise.allSettled(rows.map(async ({ id }) => {
      const res = await page.request.delete(`${api}/${id}`)
      expect(res.status(), `清理会话 ${id}`).toBe(200)
    }))
    expect.soft(deleted.filter((result) => result.status === 'rejected'), '会话清理失败').toEqual([])
  }
}

const sidebar = (page: Page) => page.getByRole('complementary', { name: '会话列表' })
const timeline = (page: Page) => page.getByRole('log', { name: '执行记录' })
const send = (page: Page) => page.getByRole('button', { name: '发送', exact: true })

test('旧会话保存思考深度期间，新建会话能独立选择且不受旧回执影响', async ({ page }) => {
  await withConversations(page, 1, async ([row]) => {
    const path = `${api}/${row.id}/assistant-model`
    const effort = page.getByRole('combobox', { name: '助手的思考深度' })
    let release!: () => void
    const hold = new Promise<void>((resolve) => { release = resolve })
    await page.route(path, async (route) => {
      await hold
      await route.continue()
    }, { times: 1 })
    const saved = page.waitForResponse((r) => r.url().endsWith(path) && r.request().method() === 'PUT')
    try {
      await expect(effort).toHaveValue('')
      await effort.selectOption('high')
      await expect(effort).toBeDisabled()
      await sidebar(page).getByRole('button', { name: '新建会话' }).click()
      await expect(effort).toBeEnabled()
      await expect(effort).toHaveValue('')
      await effort.selectOption('low')
    } finally {
      release()
    }
    expect((await saved).status()).toBe(200)
    expect(await (await page.request.get(`${api}/${row.id}`)).json()).toMatchObject({ assistant_reasoning_effort: 'high' })
    await expect(effort).toHaveValue('low')
  })
})

test('普通会话：取消或清空不改名，保存失败回滚，改名成功后刷新仍是新标题', async ({ page }) => {
  await withConversations(page, 1, async ([original]) => {
    const path = `${api}/${original.id}`
    const list = sidebar(page)
    const row = list.getByRole('listitem').filter({ has: page.getByRole('button', { name: original.title, exact: true }) })
    const edit = async (value: string, key = 'Enter') => {
      await row.hover()
      await row.getByRole('button', { name: '更多' }).click()
      const menu = page.getByRole('menu', { name: '更多' })
      await expect(menu).toHaveAttribute('data-state', 'open')
      await menu.getByRole('menuitem', { name: '重命名' }).click()
      // 输入框出现时旧菜单可能还在播放关闭动画，下一次操作不能落到正在卸载的菜单上。
      await expect(menu).toHaveCount(0)
      const input = list.getByRole('listitem').getByRole('textbox')
      await expect(input).toHaveValue(original.title)
      await input.fill(value)
      await input.press(key)
      await expect(input).toHaveCount(0)
    }
    await edit('未提交的标题', 'Escape')
    await edit('   ')
    await expect(row).toContainText('普通会话')
    for (const [title, error] of [['   ', '标题不能为空'], ['会'.repeat(81), '标题过长']]) {
      const invalid = await page.request.patch(path, { data: { title } })
      expect(invalid.status()).toBe(400)
      expect(await invalid.json()).toMatchObject({ error })
    }
    await page.route(path, (route) => route.request().method() === 'PATCH'
      ? route.fulfill({ status: 503, json: { error: '暂时无法保存' } }) : route.continue())
    await edit('暂时无法保存的标题')
    await expect(page.getByText('重命名失败，已恢复原标题', { exact: true })).toBeVisible()
    await expect(row).toBeVisible()
    await checkDetail(page, original)
    await page.unroute(path)

    const title = `${original.title} 修订`
    const saved = page.waitForResponse((r) => r.request().method() === 'PATCH' && r.url().endsWith(path))
    await edit(`  ${title}  `)
    const res = await saved
    expect(res.status()).toBe(200)
    expect(res.request().postDataJSON()).toEqual({ title })
    expect(await res.json()).toEqual({ title })
    await checkDetail(page, { ...original, title })
    await page.reload()
    await expect(list.getByRole('button', { name: title, exact: true })).toHaveAttribute('aria-current', 'true')
  })
})

test('普通会话：按标题跨页搜索，刷新失败保留当前页，重试取回最新排序，换关键词回首页', async ({ page }) => {
  await withConversations(page, 11, async (rows, keyword) => {
    const list = sidebar(page)
    const search = list.getByLabel('搜索会话')
    const next = list.getByRole('button', { name: '下一页' })
    const prev = list.getByRole('button', { name: '上一页' })
    const read = async (): Promise<Conversation[]> => {
      const res = await page.request.get(api, { params: { source: 'direct', search: keyword, limit: 50 } })
      expect(res.status()).toBe(200)
      const body = await res.json()
      expect(body).toMatchObject({ total: 11, has_more: false })
      expect(body.conversations).toEqual(expect.arrayContaining(rows.map((row) => expect.objectContaining({ ...row, task_id: '' }))))
      return body.conversations
    }
    const before = await read()
    await search.fill(`  ${keyword}  `)
    await expect(list.getByText('第 1–11 条 · 匹配 11 条')).toBeVisible()
    await list.getByLabel('每页条数').selectOption('10')
    await expect(list.getByText('第 1–10 条 · 匹配 11 条')).toBeVisible()
    await expect(list.getByRole('listitem')).toHaveCount(10)
    await expect(prev).toBeDisabled()
    const last = before[10]
    await expect(list.getByTitle(last.title, { exact: true })).toHaveCount(0)
    const secondPage = (url: URL) => url.pathname === api && url.searchParams.get('source') === 'direct'
      && url.searchParams.get('search') === keyword && url.searchParams.get('limit') === '10' && url.searchParams.get('offset') === '10'
    const loaded = page.waitForResponse((r) => secondPage(new URL(r.url())))
    await next.click()
    expect(await (await loaded).json()).toMatchObject({ total: 11, has_more: false, conversations: [{ id: last.id }] })
    await expect(list.getByTitle(last.title, { exact: true })).toBeVisible()
    await expect(next).toBeDisabled()

    await page.route(secondPage, (route) => route.fulfill({ status: 503, json: { error: '列表暂不可用' } }), { times: 1 })
    await list.getByRole('button', { name: '刷新列表' }).click()
    await expect(list.getByRole('alert')).toContainText('列表暂不可用')
    await expect(list.getByTitle(last.title, { exact: true })).toBeVisible()
    // 在另一端改名使末条移到首页，确认重试确实重新查询，而不只是关掉提示。
    const changed = rows.find((row) => row.id === last.id)!
    changed.title += ' 修订'
    expect((await page.request.patch(`${api}/${changed.id}`, { data: { title: changed.title } })).status()).toBe(200)
    const after = await read()
    expect(after[0].id).toBe(changed.id)
    await list.getByRole('button', { name: '重试' }).click()
    await expect(list.getByRole('alert')).toHaveCount(0)
    await expect(list.getByText('第 11–11 条 · 匹配 11 条')).toBeVisible()
    await expect(list.getByTitle(after[10].title, { exact: true })).toBeVisible()
    await prev.click()
    await expect(list.getByTitle(changed.title, { exact: true })).toBeVisible()
    await next.click()
    await expect(list.getByText('2 / 2')).toBeVisible()
    await search.fill(`${keyword}不存在`)
    await expect(list.getByText('没有匹配的会话')).toBeVisible()
    await search.fill(changed.id.slice(0, 16))
    await expect(list.getByText('第 1–1 条 · 匹配 1 条')).toBeVisible()
    await expect(list.getByTitle(changed.title, { exact: true })).toBeVisible()
    await expect(prev).toBeDisabled()
    await expect(next).toBeDisabled()
  })
})

async function openQuestion(page: Page, { id, title }: Conversation) {
  await checkDetail(page, { id, title })
  await expect(timeline(page).getByText(title, { exact: true })).toBeVisible()
  await expect(timeline(page).getByText(answer.content, { exact: true })).toBeVisible()
  await expect(page.getByLabel('消息用途')).toHaveValue('assistant')
  await expect(page.getByLabel('任务场景', { exact: true })).toHaveValue('')
  // 即使页面回归，也不把非纯提问请求发给服务端。
  await page.route(`${api}/${id}/messages`, (route) => {
    const req = route.request()
    if (req.method() !== 'POST') return route.continue()
    const data = req.postDataJSON()
    return data.ask_only === true && data.scenario === '' ? route.continue() : route.abort()
  })
}

async function followUp(page: Page, row: Conversation, content: string, attachment?: Attachment) {
  const path = `${api}/${row.id}/messages`
  const initial = await history(page, row.id)
  expect(initial).toHaveLength(2)
  const posted = page.waitForResponse((r) => r.request().method() === 'POST' && r.url().endsWith(path))
  await send(page).click()
  await page.getByRole('button', { name: '立即发送' }).click()
  const res = await posted
  expect(res.request().postDataJSON()).toEqual({ ...ask, content, ...(attachment && { attachments: [attachment] }) })
  expect(res.status()).toBe(200)
  expect(await res.json()).toMatchObject({ intent: 'accepted' })
  const metadata = { ask_only: true, ...(attachment && { attachments: [attachment] }) }
  await expect.poll(() => history(page, row.id, initial[1].seq)).toMatchObject([
    { role: 'user', kind: 'message', content, metadata }, answer,
  ])
  await expect(timeline(page).getByText(answer.content, { exact: true })).toHaveCount(2)
  await checkDetail(page, row)
}

test('普通会话：空白追问被拒，撤销保留草稿，重新发送只保存一轮，历史加载失败可重试', async ({ page }) => {
  await withConversations(page, 1, async ([row]) => {
    await openQuestion(page, row)
    const path = `${api}/${row.id}/messages`
    const input = page.getByLabel('消息输入')
    await input.fill('   ')
    await expect(send(page)).toBeDisabled()
    const invalid = await page.request.post(path, { data: { ...ask, content: '   ' } })
    expect(invalid.status()).toBe(400)
    expect(await invalid.json()).toMatchObject({ error: '消息内容不能为空' })
    const question = '例会在星期几？'
    await input.fill(question)
    await send(page).click()
    await page.getByRole('button', { name: '撤销发送' }).click()
    await expect(input).toHaveValue(question)
    await followUp(page, row, question)
    await expect(input).toHaveValue('')
    await expect(timeline(page).getByText(question, { exact: true })).toHaveCount(1)
    const historyURL = (url: URL) => url.pathname === path && url.searchParams.get('after_seq') === '0'
    await page.route(historyURL, (route) => route.fulfill({ status: 503, json: { error: '历史暂不可用' } }))
    await page.reload()
    const failure = page.getByRole('alert').filter({ hasText: '加载会话失败' })
    await expect(failure).toBeVisible()
    await page.unroute(historyURL)
    await failure.getByRole('button', { name: '重试' }).click()
    await expect(timeline(page).getByText(question, { exact: true })).toHaveCount(1)
    await expect(timeline(page).getByText(answer.content, { exact: true })).toHaveCount(2)
    expect(await history(page, row.id)).toHaveLength(4)
  })
})

test('普通会话：缺少文件或附件过多被拒，上传失败可重选，纯文本附件随提问保存并可下载', async ({ page }) => {
  await withConversations(page, 1, async ([row]) => {
    await openQuestion(page, row)
    const path = `${api}/${row.id}/attachments`
    const missing = await page.request.post(path, { multipart: { conversation_id: row.id } })
    expect(missing.status()).toBe(400)
    expect(await missing.json()).toMatchObject({ error: '缺少上传的文件（multipart 字段 file）' })
    const input = page.getByLabel('选择附件文件')
    const file = { name: 'notes.txt', mimeType: 'text/plain', buffer: Buffer.from('周三下午三点开例会。\n') }
    const remove = page.getByRole('button', { name: `移除附件 ${file.name}` })
    await page.route(path, (route) => route.fulfill({ status: 503, json: { error: '暂时无法上传' } }), { times: 1 })
    await input.setInputFiles(file)
    await expect(page.getByRole('alert').filter({ hasText: '上传失败 503: 暂时无法上传' })).toBeVisible()
    await expect(remove).toHaveCount(0)
    await expect(send(page)).toBeDisabled()
    const uploaded = page.waitForResponse((r) => r.request().method() === 'POST' && r.url().endsWith(path))
    await input.setInputFiles(file)
    const res = await uploaded
    expect(res.status()).toBe(201)
    const ref = { name: file.name, size: file.buffer.length, path: `.staging/conv/${row.id}/${file.name}` }
    expect(await res.json()).toMatchObject({ ...ref, conversation_id: row.id, upload_id: '' })
    await expect(remove).toBeVisible()
    await expect(page.getByText('上传失败 503: 暂时无法上传')).toHaveCount(0)
    const excess = await page.request.post(`${api}/${row.id}/messages`, {
      data: { ...ask, content: '', attachments: Array(11).fill(ref) },
    })
    expect(excess.status()).toBe(400)
    expect(await excess.json()).toMatchObject({ error: '单条消息最多携带 10 个附件' })
    await followUp(page, row, '', ref)
    await expect(remove).toHaveCount(0)
    await page.reload()
    const link = timeline(page).getByRole('link', { name: /notes\.txt/ })
    const url = `/api/workspaces/raw?path=${encodeURIComponent(ref.path)}`
    await expect(link).toHaveAttribute('download', file.name)
    await expect(link).toHaveAttribute('href', url)
    const downloaded = await page.request.get(url)
    expect(downloaded.status()).toBe(200)
    expect(await downloaded.body()).toEqual(file.buffer)
  })
})
