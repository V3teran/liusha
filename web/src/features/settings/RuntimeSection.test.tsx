import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getSettings } from '@/api/settings'
import type { SettingsDetail, SettingsByGroup } from '@/api/types'
import { RuntimeSection } from './RuntimeSection'

vi.mock('@/api/settings', () => ({
  getSettings: vi.fn(),
  patchSettings: vi.fn(),
  resetSettings: vi.fn(),
}))

const mGet = vi.mocked(getSettings)

const values: SettingsByGroup['runtime'] = {
  step_tool_timeout_seconds: 60,
  step_llm_timeout_seconds: 180,
  tool_output_window_bytes: 65536,
}

async function renderSection() {
  mGet.mockResolvedValue({ values, defaults: values, overrides: {} } as unknown as SettingsDetail<SettingsByGroup['runtime']> as never)
  render(<RuntimeSection />)
  return screen.findByLabelText('工具结果窗口（字节）')
}

describe('RuntimeSection 工具运行时', () => {
  beforeEach(() => {
    mGet.mockReset()
  })

  it('加载后按生效值渲染三个旋钮', async () => {
    await renderSection()
    expect((screen.getByLabelText('工具超时钳制（秒）') as HTMLInputElement).value).toBe('60')
    expect((screen.getByLabelText('模型调用看门狗（秒）') as HTMLInputElement).value).toBe('180')
    expect((screen.getByLabelText('工具结果窗口（字节）') as HTMLInputElement).value).toBe('65536')
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('工具结果窗口超过上限 100000 时保存禁用', async () => {
    const user = userEvent.setup()
    const input = await renderSection()
    await user.clear(input)
    await user.type(input, '200000')
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('窗口改到上限内保存恢复可用', async () => {
    const user = userEvent.setup()
    const input = await renderSection()
    await user.clear(input)
    await user.type(input, '32000')
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(false)
  })
})
