import { test, expect } from './fixtures'

test('定时模板：非法时间不写入，停用、删除和取消删除均能读回', async ({ page }) => {
  const api = page.request
  const title = `周报 ${crypto.randomUUID()}`
  const data = { title, briefs: ['整理会议纪要'], scenario: '' }
  const list = async () => {
    const res = await api.get('/api/schedules')
    expect(res.status()).toBe(200)
    return (await res.json()).items.filter((item: { title: string }) => item.title === title)
  }
  expect((await api.post('/api/tasks', { data: { ...data, cron: 'bad' } })).status()).toBe(400)
  expect(await list()).toEqual([])
  // 选半年后的月份，不让模板在本次测试期间到点。
  const month = (new Date().getUTCMonth() + 6) % 12 + 1
  const cron = `0 12 15 ${month} *`
  try {
    const res = await api.post('/api/tasks', { data: { ...data, cron } })
    expect(res.status()).toBe(201)
    const { schedule_id: id } = await res.json()
    expect(id).toBeTruthy()
    expect(await list()).toMatchObject([{ id, enabled: true, cron }])
    const path = `/api/schedules/${id}`
    expect((await api.patch(path, { data: {} })).status()).toBe(400)
    await page.goto('/tasks')
    await page.getByRole('button', { name: '定时模板' }).click()
    const toggle = page.getByLabel(`启用「${title}」`)
    await expect(toggle).toBeChecked()
    await toggle.click()
    await expect(toggle).not.toBeChecked()
    await expect.poll(list).toMatchObject([{ id, enabled: false, last_run_at: null }])
    const remove = page.getByRole('button', { name: `删除「${title}」` })
    await remove.click()
    const confirm = page.getByRole('alertdialog', { name: '删除定时模板' })
    await confirm.getByRole('button', { name: '取消' }).click()
    await expect(remove).toBeVisible()
    expect(await list()).toHaveLength(1)
    await remove.click()
    const deleted = page.waitForResponse((r) => r.request().method() === 'DELETE' && r.url().endsWith(path))
    await confirm.getByRole('button', { name: '确认删除' }).click()
    expect((await deleted).status()).toBe(200)
    await expect(confirm).toHaveCount(0)
    await expect(toggle).toHaveCount(0)
    expect(await list()).toEqual([])
    expect((await api.delete(path)).status()).toBe(404)
  } finally {
    for (const { id } of await list()) expect((await api.delete(`/api/schedules/${id}`)).status()).toBe(200)
  }
})

test('审批规则：只管理临时文本规则，批量操作区分重复提交，删除后不能冒充内置', async ({ page }) => {
  const api = page.request
  const path = '/api/approval-rules'
  const catalog = await api.get(`${path}/catalog`)
  expect(catalog.status()).toBe(200)
  expect((await catalog.json()).tools).toEqual(expect.any(Array))
  const tag = crypto.randomUUID()
  const data = {
    name: `校对 ${tag}`, description: '仅校对本次测试文本', enabled: false,
    triggers: [{ conditions: [{ match: 'is', values: [tag] }] }],
  }
  const created = await api.post(path, { data })
  expect(created.status()).toBe(201)
  const { rule: { id } } = await created.json()
  expect(id).toBeTruthy()
  const url = `${path}/${id}`
  const read = async () => {
    const result = await api.get(path)
    expect(result.status()).toBe(200)
    return (await result.json()).rules.find((r: { id: string }) => r.id === id)
  }
  try {
    expect(await read()).toMatchObject({ name: data.name, enabled: false, builtin: false })
    const description = '校对完成'
    expect((await api.put(url, { data: { ...data, description } })).status()).toBe(200)
    const batch = async (action: string, affected: number) => {
      const result = await api.post(`${path}/batch`, { data: { ids: [id], action } })
      expect(result.status()).toBe(200)
      expect(await result.json()).toEqual({ affected })
    }
    await batch('enable', 1)
    await batch('enable', 0)
    expect(await read()).toMatchObject({ description, enabled: true })
    await batch('disable', 1)
    expect((await read()).enabled).toBe(false)
    expect((await api.delete(url)).status()).toBe(200)
    expect((await api.post(`${url}/restore`)).status()).toBe(404)
    expect(await read()).toBeUndefined()
  } finally {
    if (await read()) expect((await api.delete(url)).status()).toBe(200)
  }
})

test('成员说明：只修改展示文字，单项与整组恢复后回到原值', async ({ page }) => {
  const api = page.request
  const path = '/api/agents/monitor'
  const read = async () => {
    const response = await api.get(path)
    expect(response.status()).toBe(200)
    const { agent, overrides } = await response.json()
    return { description: agent.description, fields: Object.keys(overrides) }
  }
  const original = await read()
  expect(original.fields, '只在无自定义的测试库中验证恢复').toEqual([])
  try {
    for (const suffix of ['/description', '']) {
      const description = `读书会成员 ${crypto.randomUUID()}`
      expect((await api.patch(path, { data: { description } })).status()).toBe(200)
      expect(await read()).toEqual({ description, fields: ['description'] })
      expect((await api.delete(`${path}/overrides${suffix}`)).status()).toBe(200)
      expect(await read()).toEqual(original)
    }
  } finally {
    if ((await read()).fields.includes('description')) await api.delete(`${path}/overrides/description`)
  }
})

test('空数据和失效链接：不存在的记录必须明确返回未找到，不得创建操作记录', async ({ page }) => {
  const api = page.request
  const id = crypto.randomUUID()
  const facets = await api.get('/api/findings/tasks', { params: { search: id } })
  expect(facets.status()).toBe(200)
  expect(await facets.json()).toEqual({ tasks: [], has_more: false })
  for (const path of [`findings/${id}`, `approvals/${id}`, 'traffic/9223372036854775807']) {
    expect((await api.get(`/api/${path}`)).status(), path).toBe(404)
  }
  expect((await api.patch(`/api/findings/${id}/status`, { data: { note: '记录不存在' } })).status()).toBe(404)
  expect((await api.post(`/api/approvals/${id}/decision`, { data: { decision: 'reject' } })).status()).toBe(404)
  expect((await api.put(`/api/assignments/${id}/constraints`, { data: { constraints: '只读' } })).status()).toBe(404)
  const audit = await api.get('/api/audit')
  expect(audit.status()).toBe(200)
  expect((await audit.json()).items.some((item: { target_id: string }) => item.target_id === id)).toBe(false)
})
