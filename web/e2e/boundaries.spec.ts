import { test, expect } from './fixtures'

test('附件：通用上传入口指定会话，下载内容与原文件一致', async ({ page }) => {
  const api = page.request
  const name = `notes-${crypto.randomUUID()}.txt`
  const file = { name, mimeType: 'text/plain', buffer: Buffer.from('读书会：周五下午。\n') }
  const conversation = await api.post('/api/conversations', { data: { brief: '请记录会期', scenario: '', ask_only: true } })
  expect(conversation.status()).toBe(200)
  const { conversation_id: id } = await conversation.json()
  expect(id).toBeTruthy()
  try {
    const missing = await api.post('/api/attachments', { multipart: { conversation_id: id } })
    expect(missing.status()).toBe(400)
    const upload = await api.post('/api/attachments', { multipart: { conversation_id: id, file } })
    expect(upload.status()).toBe(201)
    const { path, size, conversation_id } = await upload.json()
    expect(conversation_id).toBe(id)
    expect(size).toBe(file.buffer.length)
    expect(path).toBe(`.staging/conv/${id}/${name}`)
    const downloaded = await api.get('/api/workspaces/raw', { params: { path } })
    expect(downloaded.status()).toBe(200)
    expect(await downloaded.body()).toEqual(file.buffer)
  } finally {
    expect((await api.delete(`/api/conversations/${id}`)).status()).toBe(200)
  }
})

test('配置：缺少必填值的表单不能保存，空记录删除明确提示不存在', async ({ page }) => {
  const api = page.request
  const label = `unassigned-${crypto.randomUUID()}`
  for (const path of [`/api/tools/${label}/agents/monitor`, `/api/skills/${label}/agents/monitor`]) {
    const missing = await api.put(path, { data: {} })
    expect(missing.status()).toBe(400)
    expect((await missing.json()).error).toContain('involved')
  }
  const empty = '/api/credentials/127.0.0.1/usernames'
  const invalid = await api.put(empty, { data: {} })
  expect(invalid.status()).toBe(400)
  expect((await invalid.json()).error).toBe('用户名不能为空')
  const absent = await api.delete(`${empty}/${label}`)
  expect(absent.status()).toBe(404)
  expect((await absent.json()).error).toBe('该主机下没有这个登录身份')
})

test('公开证书下载：只核对文件响应类型与禁止缓存，不安装证书', async ({ page }) => {
  const res = await page.request.get('/api/proxy/ca.crt')
  expect(res.status()).toBe(200)
  expect(res.headers()['content-type']).toBe('application/x-x509-ca-cert')
  expect(res.headers()['content-disposition']).toMatch(/^attachment; filename=".+\.crt"$/)
  expect(res.headers()['cache-control']).toBe('no-store')
  expect((await res.body()).length).toBeGreaterThan(0)
})

test('操作记录：离线后重试，操作与操作者筛选、刷新和清空保持一致', async ({ page }) => {
  const path = '/api/audit'
  const audit = (url: URL) => url.pathname === path
  await page.route(audit, (route) => route.abort('internetdisconnected'))
  await page.goto('/audit')
  const retry = page.getByRole('button', { name: '重试' })
  await expect(retry).toBeVisible()
  await page.unroute(audit)
  const loaded = page.waitForResponse((r) => audit(new URL(r.url())) && r.status() === 200)
  await retry.click()
  const { items } = await (await loaded).json()
  expect(items.length).toBeGreaterThan(0)
  const { action, actor } = items[0]
  const actionFilter = page.getByLabel('按操作筛选')
  const actorFilter = page.getByLabel('按操作者筛选')
  await actionFilter.selectOption(action)
  const filtered = page.waitForResponse((r) => {
    const url = new URL(r.url())
    return audit(url) && url.searchParams.get('action') === action && url.searchParams.get('actor') === actor
  })
  await actorFilter.fill(actor)
  await actorFilter.press('Enter')
  const result = await (await filtered).json()
  expect(result.items.length).toBeGreaterThan(0)
  for (const item of result.items) expect(item).toMatchObject({ action, actor: expect.stringContaining(actor) })
  await page.reload()
  await expect(actionFilter).toHaveValue(action)
  await expect(actorFilter).toHaveValue(actor)
  await page.getByRole('button', { name: '清空筛选' }).click()
  await expect(actionFilter).toHaveValue('')
  await expect(actorFilter).toHaveValue('')
  await expect(page).toHaveURL(/\/audit$/)
})
