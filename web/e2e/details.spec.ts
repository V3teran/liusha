import { expect, test } from './fixtures'

// 这组只验证界面分支。记录由浏览器提供，不收集流量、不发出审批决定，也不计入真实接口覆盖。
test('审批列表：全选、部分取消、取消批量确认后焦点和选择仍在', async ({ page }) => {
  const approvals = [1, 2].map((i) => ({
    id: crypto.randomUUID(), task_id: crypto.randomUUID(), node_id: crypto.randomUUID(),
    requested_by: 'executor', rule_code: `H${i}`, rule_name: `文稿校对 ${i}`, reason: '等待复核',
    call: { tool: 'notes', arguments: { title: `第 ${i} 期` } }, status: 'pending', note: '',
    created_at: new Date().toISOString(), task_goal: '整理会议纪要', task_active: true,
    task_source: 'direct', conversation_id: crypto.randomUUID(), instruction: `校对第 ${i} 期`,
  }))
  await page.route((u) => u.pathname === '/api/approvals', (r) => r.fulfill({ json: { approvals, total: 2 } }))
  await page.goto('/approvals')
  const all = page.getByRole('checkbox', { name: '全选' })
  await all.check()
  await expect(page.getByRole('button', { name: '批准所选（2）' })).toBeEnabled()
  await page.getByRole('checkbox', { name: /^选中审批 H2/ }).uncheck()
  const selected = page.getByRole('button', { name: '批准所选（1）' })
  await selected.click()
  const list = page.getByRole('list', { name: '要批准的审批' })
  await expect(list.getByRole('listitem')).toHaveCount(1)
  await expect(list).toContainText('文稿校对 1')
  await expect(list).not.toContainText('文稿校对 2')
  await page.keyboard.press('Escape')
  await expect(list).toBeHidden()
  await expect(selected).toBeFocused()
  await page.getByRole('checkbox', { name: /^选中审批 H1/ }).uncheck()
  await expect(all).not.toBeChecked()
})

test('窄屏详情：迟到的备注不覆盖草稿，保存失败后能重试并回读', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  const id = crypto.randomUUID()
  const row = {
    id, seq: 1, severity: 'low', status: 'open', summary: '测试记录', host: '127.0.0.1',
    task_id: crypto.randomUUID(), conversation_id: crypto.randomUUID(),
    class: 'other', class_name: '其他', cwe: '', source: 'direct', created_at: new Date().toISOString(),
  }
  let note = '原备注'
  let attempts = 0
  let release!: () => void
  const ready = new Promise<void>((resolve) => { release = resolve })
  await page.route((u) => u.pathname === '/api/findings', (r) => r.fulfill({ json: { findings: [row], total: 1, page: 1, size: 50 } }))
  await page.route(`/api/findings/${id}`, async (r) => {
    await ready
    await r.fulfill({ json: { ...row, triage_note: note } })
  })
  await page.route(`/api/findings/${id}/status`, (r) => {
    attempts++
    if (attempts === 1) return r.fulfill({ status: 503, json: { error: '保存暂时不可用' } })
    note = r.request().postDataJSON().note
    // 保存回执不补查关联会话与来源；这两项必须沿用之前的详情。
    return r.fulfill({ json: { ok: true, finding: { ...row, conversation_id: '', source: '', triage_note: note } } })
  })
  await page.goto(`/findings?selected=${id}`)
  const drawer = page.getByRole('dialog')
  const input = drawer.getByLabel('备注')
  const save = drawer.getByRole('button', { name: '保存处置' })
  const detail = page.waitForResponse((res) => res.url().endsWith(`/api/findings/${id}`))
  try {
    await input.fill('人工复核记录')
  } finally {
    release()
  }
  await detail
  await expect(input).toHaveValue('人工复核记录')
  await save.click()
  await expect(drawer.getByRole('alert')).toContainText('保存暂时不可用')
  await expect(input).toHaveValue('人工复核记录')
  await save.click()
  await expect.poll(() => note).toBe('人工复核记录')
  await expect(drawer.getByRole('alert')).toHaveCount(0)
  await expect(input).toBeEnabled()
  await expect(drawer.getByRole('link', { name: '工作群' })).toHaveAttribute('href', `/conversations/direct?conversation=${row.conversation_id}`)
  await page.goto(`/findings?selected=${id}`)
  await expect(input).toHaveValue(note)
  expect(attempts).toBe(2)
})

test('流量详情：空列表中的深链加载失败可重试，关闭后清除选中项', async ({ page }) => {
  const path = '/api/traffic/123'
  const detail = {
    id: 123, host: '127.0.0.1', path: '/notes', method: 'GET', url: 'http://127.0.0.1/notes',
    content_type: 'text/plain', status_code: 200, resp_len: 5, captured_at: new Date().toISOString(),
    request_raw: 'GET /notes HTTP/1.1', response_raw: 'HTTP/1.1 200 OK\r\n\r\nnotes', consumed_by: [],
  }
  // 列表为空是这条深链测试的前提，不能依赖共享库里恰好没有同名记录。
  await page.route((url) => url.pathname === '/api/traffic', (r) =>
    r.fulfill({ json: { items: [], total: 0, page: 1, size: 50 } }),
  )
  await page.route(path, (r) => r.fulfill({ status: 500, json: { error: '详情暂不可用' } }))
  await page.goto('/traffic?selected=123')
  await expect(page.getByText('详情暂不可用')).toBeVisible()
  await page.unroute(path)
  await page.route(path, (r) => r.fulfill({ json: detail }))
  await page.getByRole('button', { name: '重试' }).click()
  await expect(page.getByText(detail.url, { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '关闭详情' }).click()
  await expect(page).toHaveURL(/\/traffic$/)
  await expect(page.getByText(detail.url, { exact: true })).toBeHidden()
})
