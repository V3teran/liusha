import { randomUUID } from 'node:crypto'
import { test, expect } from './fixtures'

const resources = [
  { key: 'scenario', noun: '场景', description: '说明', tab: '场景内容', body: /^场景正文/, title: '会议记录' },
  { key: 'skill', noun: '技能', description: '描述', tab: '知识内容', body: /^技能文档/, title: '写作练习' },
] as const

for (const resource of resources) {
  const { key, noun } = resource
  const path = `/${key}s`
  const api = `/api${path}`

  test(`${path} 自建${noun}：新建、查阅、修改、删除，不可重置或恢复`, async ({ page }) => {
    const tag = randomUUID()
    const initial = {
      name: `${resource.title} ${tag}`,
      description: '读书会初稿',
      body: '# 读书会\n\n周五下午讨论散文。',
    }
    const edited = {
      name: `${resource.title}定稿 ${tag}`,
      description: '读书会定稿',
      body: '# 读书会\n\n周六上午讨论散文和诗歌。',
    }
    const category = key === 'skill' ? { category: '写作' } : {}
    const search = page.getByRole('textbox', { name: `搜索${noun}` })
    const empty = page.getByText(`没有匹配的${noun}`, { exact: true })
    const drawer = page.getByRole('dialog')
    const name = drawer.getByLabel(/^名称/)
    const description = drawer.getByLabel(resource.description)
    const contentTab = drawer.getByRole('tab', { name: resource.tab })
    const body = drawer.getByLabel(resource.body)
    const save = drawer.getByRole('button', { name: '保存', exact: true })

    function waitForWrite(method: string, pathname: string) {
      return page.waitForResponse(
        r => r.request().method() === method && new URL(r.url()).pathname === pathname,
        { timeout: 15_000 },
      )
    }

    async function searchOwn() {
      await search.fill(tag)
      await search.press('Enter')
    }

    async function openOwn(item: typeof initial) {
      const card = page.getByRole('button').filter({ has: page.getByText(item.name, { exact: true }) })
      await expect(card).toContainText('自建')
      await expect(card).toContainText(item.description)
      await card.click()
      await expect(name).toHaveValue(item.name)
      await expect(description).toHaveValue(item.description)
      if (key === 'skill') {
        await expect(drawer.getByLabel('分类')).toHaveValue('写作')
        await expect(drawer.getByLabel('分类')).toBeDisabled()
      }
      await expect(save).toBeDisabled()
      await expect(drawer.getByRole('button', { name: /恢复出厂/ })).toHaveCount(0)
      await contentTab.click()
      await expect(body).toHaveValue(item.body)
      await expect(drawer.getByRole('button', { name: /恢复出厂/ })).toHaveCount(0)
    }

    await page.goto(path)
    await searchOwn()
    await expect(empty).toBeVisible()
    await page.getByRole('button', { name: '新建', exact: true }).click()
    await expect(drawer).toHaveAccessibleName(`新建${noun}`)
    await name.fill(initial.name)
    if (key === 'skill') await drawer.getByLabel('分类').fill('写作')
    await description.fill(initial.description)
    await expect(save).toBeDisabled()
    await contentTab.click()
    await body.fill(initial.body)

    try {
      const [created] = await Promise.all([waitForWrite('POST', api), save.click()])
      expect(created.status()).toBe(201)
      const record = await created.json()
      expect(record).toMatchObject({ ...initial, ...category, is_builtin: false })
      expect(record.code).toMatch(/^[a-z0-9-]+$/)
      const url = `${api}/${record.code}`
      const checkDetail = async (item: typeof initial) => {
        const response = await page.request.get(url)
        expect(response.status()).toBe(200)
        const detail = await response.json()
        expect(detail[key]).toMatchObject({ ...item, ...category, code: record.code, is_builtin: false, enabled: true })
        expect(detail.defaults).toBeNull()
        expect(detail.overrides).toEqual({})
        expect(detail.shadows_builtin).toBe(false)
      }
      await expect(drawer).toBeHidden()
      await checkDetail(initial)
      await openOwn(initial)
      await body.fill(edited.body)
      await drawer.getByRole('tab', { name: '基本信息' }).click()
      await name.fill(edited.name)
      await description.fill(edited.description)
      const [updated] = await Promise.all([waitForWrite('PATCH', url), save.click()])
      expect(updated.status()).toBe(200)
      await expect(drawer).toBeHidden()
      await checkDetail(edited)

      // 自建内容没有出厂基线。分别拒绝单字段和整体重置，并且不能改动已保存的内容。
      for (const suffix of ['/overrides/body', '/overrides']) {
        const reset = await page.request.delete(url + suffix)
        expect(reset.status()).toBe(409)
        expect(await reset.json()).toEqual({ error: `自建${noun}没有出厂内容可恢复` })
        await checkDetail(edited)
      }

      await page.reload()
      await searchOwn()
      await openOwn(edited)
      await drawer.getByRole('button', { name: '删除', exact: true }).click()
      const confirm = page.getByRole('alertdialog', { name: `删除${noun}` })
      await expect(confirm).toContainText(edited.name)
      await expect(confirm).toContainText('不可恢复')
      const [deleted] = await Promise.all([
        waitForWrite('DELETE', url),
        confirm.getByRole('button', { name: '确认删除' }).click(),
      ])
      expect(deleted.status()).toBe(204)
      await expect(drawer).toBeHidden()
      await expect(empty).toBeVisible()
      expect((await page.request.get(url)).status()).toBe(404)

      const restore = await page.request.post(`${url}/restore`)
      expect(restore.status()).toBe(404)
      expect(await restore.json()).toEqual({ error: '资源不存在' })
      expect((await page.request.get(url)).status()).toBe(404)
    } finally {
      // 即便新建响应没能解析，也只清理本次随机名称对应的自建记录。
      const result = await page.request.get(api, { params: { search: tag } })
      expect(result.status()).toBe(200)
      const rows = (await result.json())[`${key}s`]
      for (const row of rows) {
        if (row.is_builtin !== false || (row.name !== initial.name && row.name !== edited.name)) continue
        const removed = await page.request.delete(`${api}/${encodeURIComponent(row.code)}`)
        expect(removed.status()).toBe(204)
      }
    }
  })
}
