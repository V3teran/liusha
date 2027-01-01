import type { Page } from '@playwright/test'
import { expect } from './fixtures'

// 只使用本次时间线用例创建且已经结束的记录，不依赖其他用例的顺序或历史数据。
export async function checkHistory(page: Page, id: string) {
  const api = page.request
  const path = `/api/tasks/${id}`
  const read = async (suffix: string) => {
    const res = await api.get(path + suffix)
    expect(res.status(), suffix).toBe(200)
    return res.json()
  }
  const detail = await read('')
  expect(detail).toMatchObject({ id, status: 'completed', ending: 'converged' })
  expect(await read('/run')).toEqual({ run: null })
  expect((await read('/endings')).items).toMatchObject([{ task_id: id, status: detail.status, ending: detail.ending }])
  const graph = await read('/exploration/graph')
  expect(graph.nodes.length).toBeGreaterThan(0)
  expect(graph.nodes.every((n: { task_id: string }) => n.task_id === id)).toBe(true)
  expect((await read('/exploration/settlement')).outstanding.actions).toEqual([])
  expect(await read('/exploration/verifications')).toEqual({ verifications: [] })
  const batch = `/api/assignments/${detail.assignment_id}/constraints`
  const constraints = '会议记录只保留日期。'
  expect((await api.put(batch, { data: { constraints } })).status()).toBe(200)
  expect(await read('')).toMatchObject({ batch_constraints: constraints, status: 'completed' })
  expect((await api.patch(path, { data: { goal: '  ' } })).status()).toBe(400)
  expect((await api.post(`${path}/control`, { data: {} })).status()).toBe(400)
  expect((await api.post(`${path}/actions`, { data: {} })).status()).toBe(400)
  expect((await api.post(`${path}/actions/${crypto.randomUUID()}/reject`, { data: {} })).status()).toBe(400)
  expect(await read('')).toMatchObject({ goal: detail.goal, status: detail.status, ending: detail.ending })
}

export async function checkAnnouncement(page: Page, conversation: string) {
  const api = page.request
  const path = `/api/conversations/${conversation}`
  const read = async () => (await (await api.get(`${path}/workgroup`)).json())
  expect(await read()).toMatchObject({ version: 0, can_manage: true })
  await page.getByRole('button', { name: '群公告', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: '群公告' })
  await dialog.getByRole('button', { name: '发布公告' }).click()
  await dialog.getByLabel('第 1 条', { exact: true }).fill('例会改为周四。')
  await dialog.getByRole('button', { name: '发布', exact: true }).click()
  await expect(dialog.getByText('第 1 版', { exact: true })).toBeVisible()
  const announcement = `${path}/announcement`
  const conflict = await api.put(announcement, { data: { content: '旧版本', version: 0 } })
  expect(conflict.status()).toBe(409)
  expect(await read()).toMatchObject({ version: 1, announcement: { content: '例会改为周四。' } })
  await dialog.getByRole('button', { name: '删除公告' }).click()
  await page.getByRole('button', { name: '确认删除' }).click()
  await expect(dialog.getByText('暂无群公告')).toBeVisible()
  await dialog.getByRole('button', { name: '历史版本' }).click()
  await expect(dialog.getByText('已删除公告')).toBeVisible()
  const history = await api.get(`${announcement}/history`)
  expect(history.status()).toBe(200)
  expect((await history.json()).items).toMatchObject([
    { version: 2, deleted: true }, { version: 1, deleted: false, content: '例会改为周四。' },
  ])
  await page.keyboard.press('Escape')
  await expect(dialog).toBeHidden()
}

export async function checkFiles(page: Page, assignment: string, task: string) {
  const api = page.request
  const name = `notes-${crypto.randomUUID()}`
  const dir = `${assignment}/${task}/${name}`
  const file = `${dir}/会议记录.txt`
  const path = '/api/workspaces/content'
  const params = { path: file }
  const text = '例会安排：周四下午三点。'
  const create = async (kind: string, value: string) => {
    await page.getByRole('button', { name: `新建${kind}` }).click()
    await page.getByLabel('新建路径').fill(value)
    await page.getByRole('button', { name: '确认新建' }).click()
    await expect(page.getByLabel('新建路径')).toBeHidden()
  }
  await page.goto('/workspace')
  try {
    await create('目录', dir)
    await create('文件', file)
    const editor = page.locator('.cm-content[contenteditable=true]')
    await editor.click()
    await page.keyboard.insertText(text)
    const save = page.getByRole('button', { name: '保存', exact: true })
    const current = (url: URL) => url.pathname === path && url.searchParams.get('path') === file
    await page.route(current, (route) => route.request().method() === 'PUT'
      ? route.fulfill({ status: 503, json: { error: '暂时不可写' } }) : route.continue())
    await save.click()
    await expect(page.getByText(/保存失败：.*草稿已保留/).first()).toBeVisible()
    await expect(editor).toContainText(text)
    expect((await (await api.get(path, { params })).json()).content).toBe('')
    await page.unroute(current)
    await save.click()
    await expect(save).toBeDisabled()
    expect((await api.post(path, { params, data: Buffer.from('重复提交') })).status()).toBe(409)
    const saved = await api.get(path, { params })
    expect(saved.status()).toBe(200)
    expect(await saved.json()).toMatchObject({ binary: false, content: text })
    const downloaded = page.waitForEvent('download')
    await page.getByRole('button', { name: '下载', exact: true }).click()
    const download = await downloaded
    expect(download.suggestedFilename()).toBe('会议记录.txt')
    const bytes = await (await download.createReadStream()).toArray()
    expect(Buffer.concat(bytes)).toEqual(Buffer.from(text))
    const binary = Buffer.from([0, 255, 1, 0])
    const bin = `${dir}/sample.bin`
    expect((await api.post(path, { params: { path: bin }, data: binary })).status()).toBe(201)
    await page.reload()
    await page.getByLabel('搜索工作区').fill(name)
    await page.getByText('sample.bin', { exact: true }).click()
    await expect(page.getByLabel('文件内容预览', { exact: true })).toHaveValue(binary.toString('base64'))
    await expect(save).toHaveCount(0)
    const raw = await api.get('/api/workspaces/raw', { params: { path: bin } })
    expect(await raw.body()).toEqual(binary)
  } finally {
    const removed = await api.delete('/api/workspaces', { params: { path: `${dir}/` } })
    expect(removed.status()).toBe(200)
  }
  expect((await api.get(path, { params })).status()).toBe(404)
}
