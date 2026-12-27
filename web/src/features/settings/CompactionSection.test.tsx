import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getSettings } from '@/api/settings'
import type { SettingsDetail, SettingsByGroup } from '@/api/types'
import { CompactionSection } from './CompactionSection'

vi.mock('@/api/settings', () => ({
  getSettings: vi.fn(),
  patchSettings: vi.fn(),
  resetSettings: vi.fn(),
}))

const mGet = vi.mocked(getSettings)

const values: SettingsByGroup['compaction'] = {
  planner_context_ratio: 0.6,
  executor_context_ratio: 0.6,
  evaluator_context_ratio: 0.6,
  monitor_context_ratio: 0.6,
}

async function renderSection() {
  mGet.mockResolvedValue({ values, defaults: values, overrides: {} } as unknown as SettingsDetail<SettingsByGroup['compaction']> as never)
  render(<CompactionSection />)
  return screen.findByLabelText(/规划者历史预算/)
}

describe('CompactionSection 上下文压缩', () => {
  beforeEach(() => {
    mGet.mockReset()
  })

  it('加载后按生效值渲染四个角色的历史预算', async () => {
    await renderSection()
    for (const label of ['规划者历史预算', '执行者历史预算', '评估者历史预算', '监察者历史预算']) {
      expect((screen.getByLabelText(new RegExp(label)) as HTMLInputElement).value).toBe('0.6')
    }
    expect(screen.getAllByText('× 上下文窗口')).toHaveLength(4)
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('比例超过 0.9 时保存禁用', async () => {
    const user = userEvent.setup()
    const input = await renderSection()
    await user.clear(input)
    await user.type(input, '0.95')
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('比例改到 0.9（边界内）保存可用', async () => {
    const user = userEvent.setup()
    const input = await renderSection()
    await user.clear(input)
    await user.type(input, '0.9')
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(false)
  })
})
