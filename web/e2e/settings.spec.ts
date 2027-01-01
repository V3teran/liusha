import { test, expect } from './fixtures'

const compactionPath = '/api/settings/compaction'

type CompactionDetail = {
  values: Record<string, number>
  defaults: Record<string, number>
  overrides: Record<string, { baseline: number | null; default_changed: boolean; matches_default: boolean }>
}

test('系统：切换搜索分区和空结果不丢草稿，越界不能保存，放弃后还原', async ({ page }) => {
  await page.goto('/settings')
  const search = page.getByRole('textbox', { name: '搜索配置项' })
  const history = page.getByRole('region', { name: '上下文压缩' })
  const runtime = page.getByRole('region', { name: '工具运行时' })
  const ratio = history.getByRole('spinbutton', { name: '规划者历史预算' })
  const save = history.getByRole('button', { name: '保存', exact: true })
  const original = await ratio.inputValue()
  const draft = original === '0.9' ? '0.85' : '0.9'
  await expect(save).toBeDisabled()
  await ratio.fill(draft)
  await expect(save).toBeEnabled()

  await search.fill('  LLM  ')
  await expect(runtime).toBeVisible()
  await expect(history).toBeHidden()
  await search.fill('没有这种配置项')
  await expect(page.getByText('没有匹配的配置项')).toBeVisible()
  await expect(runtime).toBeHidden()
  await expect(history).toBeHidden()
  await search.fill('Token')
  await expect(runtime).toBeHidden()
  await expect(ratio).toHaveValue(draft)
  await page.getByRole('button', { name: '清空筛选' }).click()
  await expect(search).toHaveValue('')
  await expect(runtime).toBeVisible()
  await expect(ratio).toHaveValue(draft)
  await expect(history.getByText('有未保存改动')).toBeVisible()

  for (const invalid of ['0', '0.95']) {
    await ratio.fill(invalid)
    await expect(ratio).toHaveValue(invalid)
    await expect(save).toBeDisabled()
  }
  await history.getByRole('button', { name: '放弃' }).click()
  await expect(ratio).toHaveValue(original)
  await expect(history.getByText('有未保存改动')).toBeHidden()
  await expect(save).toBeDisabled()
})

test('系统：只保存改动的历史预算，拒绝非法组合，单项和整组恢复后刷新读回', async ({ page }) => {
  const read = async (): Promise<CompactionDetail> => {
    const response = await page.request.get(compactionPath)
    expect(response.status()).toBe(200)
    return response.json()
  }
  const original = await read()
  // 旧版或出厂值变更前的基线无法通过 PATCH 重建，不覆盖这样的测试数据。
  for (const state of Object.values(original.overrides)) {
    expect(state.baseline).not.toBeNull()
    expect(state.default_changed || state.matches_default).toBe(false)
  }
  const defaults = original.defaults
  const plannerValue = defaults.planner_context_ratio === 0.9 ? 0.85 : 0.9
  const monitorValue = defaults.monitor_context_ratio === 0.65 ? 0.7 : 0.65
  const monitorDraft = defaults.monitor_context_ratio === 0.75 ? 0.8 : 0.75
  const changes = { planner_context_ratio: plannerValue, monitor_context_ratio: monitorValue }
  const history = page.getByRole('region', { name: '上下文压缩' })
  const planner = history.getByRole('spinbutton', { name: '规划者历史预算' })
  const monitor = history.getByRole('spinbutton', { name: '监察者历史预算' })
  const save = history.getByRole('button', { name: '保存', exact: true })
  const resetGroup = history.getByRole('button', { name: '本组恢复出厂' })
  const confirmReset = async (name: string, path: string) => {
    const dialog = page.getByRole('alertdialog', { name, exact: true })
    const [response] = await Promise.all([
      page.waitForResponse((r) => r.request().method() === 'DELETE' && r.url().endsWith(path)),
      dialog.getByRole('button', { name, exact: true }).click(),
    ])
    expect(response.status()).toBe(200)
    await expect(dialog).toBeHidden()
  }

  try {
    if (Object.keys(original.overrides).length) {
      expect((await page.request.delete(`${compactionPath}/overrides`)).status()).toBe(200)
    }
    await page.goto('/settings')
    await expect(planner).toHaveValue(String(defaults.planner_context_ratio))
    await planner.fill(String(plannerValue))
    await monitor.fill(String(monitorValue))
    const [response] = await Promise.all([
      page.waitForResponse((r) => r.request().method() === 'PATCH' && r.url().endsWith(compactionPath)),
      save.click(),
    ])
    expect(response.status()).toBe(200)
    expect(response.request().postDataJSON()).toEqual(changes)
    await expect(history.getByText('已保存并生效')).toBeVisible()
    await expect(save).toBeDisabled()
    const saved = await read()
    expect(saved.values).toEqual({ ...defaults, ...changes })
    expect(Object.keys(saved.overrides).sort()).toEqual(Object.keys(changes).sort())

    // 同一提交里另一项合法，也不能部分写入。
    const invalid = await page.request.patch(compactionPath, {
      data: { planner_context_ratio: 0.95, monitor_context_ratio: monitorDraft },
    })
    expect(invalid.status()).toBe(400)
    expect(await read()).toEqual(saved)
    await page.reload()
    await expect(planner).toHaveValue(String(plannerValue))
    await expect(monitor).toHaveValue(String(monitorValue))
    // Field 把状态条放在对应 label 旁边，而非 label 里面。
    const plannerField = history.locator('label', { hasText: '规划者历史预算' }).locator('..')
    await plannerField.getByRole('button', { name: '对比出厂' }).click()
    await expect(plannerField.locator('dd')).toHaveText([String(defaults.planner_context_ratio), String(plannerValue)])

    // 单项恢复立即落库，另一项既保留原自定义，又不提前写入新草稿。
    await monitor.fill(String(monitorDraft))
    await plannerField.getByRole('button', { name: '恢复出厂', exact: true }).click()
    await confirmReset('恢复出厂', `${compactionPath}/overrides/planner_context_ratio`)
    await expect(planner).toHaveValue(String(defaults.planner_context_ratio))
    await expect(monitor).toHaveValue(String(monitorDraft))
    await expect(save).toBeEnabled()
    const single = await read()
    expect(single.values).toEqual({ ...defaults, monitor_context_ratio: monitorValue })
    expect(Object.keys(single.overrides)).toEqual(['monitor_context_ratio'])
    await history.getByRole('button', { name: '放弃' }).click()
    await expect(monitor).toHaveValue(String(monitorValue))
    await page.reload()
    await expect(planner).toHaveValue(String(defaults.planner_context_ratio))
    await expect(monitor).toHaveValue(String(monitorValue))

    await planner.fill(String(plannerValue))
    await save.click()
    await expect(history.getByText('已保存并生效')).toBeVisible()
    await expect(history).toContainText('已自定义 2 项')
    expect(await read()).toEqual(saved)
    await resetGroup.click()
    await page.getByRole('alertdialog', { name: '本组恢复出厂' }).getByRole('button', { name: '取消' }).click()
    await expect(resetGroup).toBeVisible()
    expect(await read()).toEqual(saved)
    await resetGroup.click()
    await confirmReset('本组恢复出厂', `${compactionPath}/overrides`)
    await expect(planner).toHaveValue(String(defaults.planner_context_ratio))
    await expect(monitor).toHaveValue(String(defaults.monitor_context_ratio))
    await expect(resetGroup).toBeHidden()
    expect(await read()).toEqual({ defaults, values: defaults, overrides: {} })
    await page.reload()
    await expect(planner).toHaveValue(String(defaults.planner_context_ratio))
    await expect(monitor).toHaveValue(String(defaults.monitor_context_ratio))
    await expect(resetGroup).toBeHidden()
    await expect(save).toBeDisabled()
  } finally {
    // 数值写回出厂值会删除对应的自定义；原先已有的自定义也一并还原。
    expect((await page.request.patch(compactionPath, { data: original.values })).status()).toBe(200)
    expect(await read()).toEqual(original)
  }
})

test('外壳：手机导航可关闭、跳转后自动收起，主题偏好刷新后沿用到桌面', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await page.emulateMedia({ colorScheme: 'light' })
  await page.goto('/overview')
  const open = page.getByRole('button', { name: '打开导航' })
  const drawer = page.getByRole('dialog', { name: '导航', exact: true })
  const root = page.locator('html')
  await open.click()
  await expect(drawer.getByRole('link', { name: '概览', exact: true })).toHaveAttribute('aria-current', 'page')
  await page.keyboard.press('Escape')
  await expect(drawer).toBeHidden()
  await expect(open).toBeFocused()

  await open.click()
  await drawer.getByRole('button', { name: '切换到深色模式' }).click()
  await expect(root).toHaveClass(/\bdark\b/)
  await drawer.getByRole('link', { name: '系统', exact: true }).click()
  await expect(page).toHaveURL(/\/settings$/)
  await expect(drawer).toBeHidden()
  await expect(page.getByRole('heading', { name: '系统', level: 1 })).toBeVisible()
  await page.reload()
  await expect(open).toBeVisible()
  await expect(root).toHaveClass(/\bdark\b/)
  await open.click()
  await expect(drawer.getByRole('link', { name: '系统', exact: true })).toHaveAttribute('aria-current', 'page')
  await expect(drawer.getByRole('button', { name: '切换到浅色模式' })).toBeVisible()

  await page.setViewportSize({ width: 1280, height: 800 })
  await expect(drawer).toBeHidden()
  await expect(open).toBeHidden()
  const sidebar = page.getByRole('complementary', { name: '侧栏' })
  await sidebar.getByRole('button', { name: '切换到浅色模式' }).click()
  await expect(root).not.toHaveClass(/\bdark\b/)
  await page.emulateMedia({ colorScheme: 'dark' })
  await page.reload()
  await expect(sidebar.getByRole('button', { name: '切换到深色模式' })).toBeVisible()
  await expect(root).not.toHaveClass(/\bdark\b/)
})
