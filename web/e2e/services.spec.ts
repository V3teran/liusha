import { once } from 'node:events'
import { createServer } from 'node:http'
import { test, expect } from './fixtures'

// 只模拟上游服务，控制台的请求、校验、保存、读回和删除走真接口。
async function withLocalService(check: (url: string) => Promise<void>) {
  const server = createServer((req, res) => {
    const path = new URL(req.url!, 'http://127.0.0.1').pathname
    const json = (value: unknown) => {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify(value))
    }
    req.resume()
    if (path.endsWith('/models')) return json({ data: [{ id: 'paper' }, { id: 'notes' }, { id: 'paper' }] })
    if (path.endsWith('/chat/completions')) {
      return json({ model: 'notes', choices: [{ message: { role: 'assistant', content: 'OK' }, finish_reason: 'stop' }] })
    }
    if (path.endsWith('/embeddings')) return json({ data: [{ index: 0, embedding: Array(1024).fill(0.01) }] })
    if (path.endsWith('/rerank')) return json({ results: [{ index: 0, relevance_score: 0.9 }] })
    if (path.endsWith('/search')) return json({ results: [{ title: '本地笔记', url: 'http://127.0.0.1/notes', content: '会议纪要' }] })
    res.writeHead(404).end()
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  try {
    const addr = server.address()
    if (!addr || typeof addr === 'string') throw new Error('回环服务未就绪')
    await check(`http://127.0.0.1:${addr.port}`)
  } finally {
    await new Promise<void>((resolve) => server.close(() => resolve()))
  }
}

test('对话模型：本地连接、候选去重、临时配置读回与引用冲突', async ({ page }) => {
  const api = page.request
  const path = '/api/models/providers'
  await withLocalService(async (url) => {
    const target = { type: 'openai_chat_completions', base_url: url, api_key: crypto.randomUUID() }
    const data = {
      ...target, default_model: 'notes', display_name: `本地笔记 ${crypto.randomUUID()}`,
      max_tokens: 4096, context_window: 64000, enabled: true,
    }
    const list = await api.post(`${path}/models`, { data: target })
    expect(list.status()).toBe(200)
    expect(await list.json()).toMatchObject({ status: 'ok', models: ['notes', 'paper'] })
    expect((await api.post(`${path}/diagnose`, { data: target })).status()).toBe(400)
    const probe = await api.post(`${path}/diagnose`, { data })
    expect(probe.status()).toBe(200)
    expect((await probe.json()).ok).toBe(true)
    const pools = '/api/models/pools'
    const pool = `${pools}/assistant`
    const { pools: rows } = await (await api.get(pools)).json()
    const before = rows.find((p: { role: string }) => p.role === 'assistant')
    expect(before.members).toEqual([{ provider_code: 'fake-assistant', tier: 1 }])
    expect(rows.find((p: { role: string }) => p.role === 'default')?.members ?? []).toEqual([])
    const created = await api.post(path, { data })
    expect(created.status()).toBe(200)
    const { provider: { code } } = await created.json()
    expect(code).toBeTruthy()
    const row = `${path}/${code}`
    try {
      const detail = await api.get(row)
      expect(detail.status()).toBe(200)
      expect(await detail.text()).not.toContain(target.api_key)
      expect((await detail.json()).provider).toMatchObject({ code, display_name: data.display_name, default_model: 'notes' })
      const members = [{ provider_code: code, tier: 1 }]
      expect((await api.put(pool, { data: { members } })).status()).toBe(200)
      expect((await api.delete(row)).status()).toBe(409)
      const options = async () => {
        const res = await api.get('/api/conversations/assistant-models')
        expect(res.status()).toBe(200)
        return res.json()
      }
      expect((await options()).defaults).toMatchObject([{ code }])
      expect((await api.delete(pool)).status()).toBe(200)
      expect((await options()).defaults).toEqual([])
      await page.goto('/conversations/direct')
      const selector = page.getByRole('combobox', { name: '助手的模型' })
      await expect(selector.locator('option[value=""]')).toHaveText('跟随缺省（助手还没配模型）')
      await expect(selector.locator(`option[value="${code}"]`)).toHaveText(data.display_name)
    } finally {
      expect((await api.put(pool, { data: { members: before.members } })).status()).toBe(200)
      expect((await api.delete(row)).status()).toBe(200)
    }
    expect((await api.get(row)).status()).toBe(404)
  })
})

test('检索模型：仅连接回环替身，保存、复测、清除后回到无密钥状态', async ({ page }) => {
  const api = page.request
  const path = '/api/models/retrieval'
  const read = async () => (await (await api.get(path)).json()).retrieval
  const before = await read()
  expect(before.key_present, '隔离库不应已有检索密钥').toBe(false)
  await withLocalService(async (url) => {
    const config = { base_url: url, embedding_model: 'notes-embedding', rerank_model: 'notes-ranking' }
    const key = crypto.randomUUID()
    try {
      const saved = await api.put(path, { data: { ...config, api_key: key } })
      expect(saved.status()).toBe(200)
      expect(await saved.text()).not.toContain(key)
      expect(await read()).toMatchObject({ ...config, key_present: true })
      const diagnosis = await api.post(`${path}/diagnose`, { data: config })
      expect(diagnosis.status()).toBe(200)
      expect(await diagnosis.json()).toMatchObject({ ok: true, steps: [{ status: 'ok' }, { status: 'ok' }] })
    } finally {
      expect((await api.delete(`${path}/key`)).status()).toBe(200)
      expect((await api.put(path, { data: { base_url: before.base_url, embedding_model: before.embedding_model, rerank_model: before.rerank_model } })).status()).toBe(200)
    }
    expect(await read()).toMatchObject({ key_present: false, base_url: before.base_url })
    expect((await api.post(`${path}/diagnose`, { data: config })).status()).toBe(400)
  })
})

test('搜索服务：本地结果、停用配置、排序与过期列表冲突', async ({ page }) => {
  const api = page.request
  const path = '/api/search-services'
  const read = async () => {
    const res = await api.get(path)
    expect(res.status()).toBe(200)
    return (await res.json()).services as { id: string; endpoint: string }[]
  }
  const ids = async () => (await read()).map((r) => r.id)
  const before = await ids()
  await withLocalService(async (url) => {
    const data = { protocol: 'searxng_search', endpoint: `${url}/search`, enabled: false }
    const probe = await api.post(`${path}/diagnose`, { data })
    expect(probe.status()).toBe(200)
    expect(await probe.json()).toMatchObject({ ok: true, result_count: 1, titles: ['本地笔记'] })
    const created: string[] = []
    try {
      for (const prefix of ['a', 'b']) {
        const res = await api.post(path, { data: { ...data, endpoint: `${url}/${prefix}/search` } })
        expect(res.status()).toBe(201)
        const { service } = await res.json()
        created.push(service.id)
        expect(service.enabled).toBe(false)
      }
      const [a, b] = created
      const edited = await api.put(`${path}/${a}`, { data })
      expect(edited.status()).toBe(200)
      expect((await read()).find((r) => r.id === a)?.endpoint).toBe(data.endpoint)
      const order = (ids: string[]) => api.put(`${path}/order`, { data: { ids } })
      expect((await order([...before, a])).status()).toBe(409)
      expect(await ids()).toEqual([...before, a, b])
      expect((await order([...before, b, a])).status()).toBe(200)
      expect(await ids()).toEqual([...before, b, a])
    } finally {
      for (const id of created) expect((await api.delete(`${path}/${id}`)).status()).toBe(200)
    }
    expect(await ids()).toEqual(before)
  })
})
