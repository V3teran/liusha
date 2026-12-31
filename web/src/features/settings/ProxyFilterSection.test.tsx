import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getSettings, patchSettings } from '@/api/settings'
import type { SettingsDetail, SettingsByGroup } from '@/api/types'
import { ProxyFilterSection } from './ProxyFilterSection'

vi.mock('@/api/settings', () => ({
  getSettings: vi.fn(),
  patchSettings: vi.fn(),
  resetSettings: vi.fn(),
}))

const mGet = vi.mocked(getSettings)
const mPatch = vi.mocked(patchSettings)

function detail(values: SettingsByGroup['proxy_filter']): SettingsDetail<SettingsByGroup['proxy_filter']> {
  return { values, defaults: values, overrides: {} }
}

const values: SettingsByGroup['proxy_filter'] = {
  allow_hosts: ['a.com'],
  exclude_hosts: [],
  exclude_methods: [],
  exclude_upgrade_protocols: [],
  exclude_suffixes: [],
  exclude_content_types: [],
  exclude_status_codes: [],
  max_request_body_bytes: 100,
  max_response_body_bytes: 200,
}

async function renderSection() {
  mGet.mockResolvedValue(detail(values) as never)
  render(<ProxyFilterSection />)
  // 等到字段渲染出来（加载完成后才有表单）
  return screen.findByLabelText('放行主机白名单')
}

describe('ProxyFilterSection 代理流量过滤规则', () => {
  beforeEach(() => {
    mGet.mockReset()
    mPatch.mockReset()
  })

  it('加载后按生效值渲染各字段', async () => {
    await renderSection()
    expect((screen.getByLabelText('放行主机白名单') as HTMLTextAreaElement).value).toBe('a.com')
    expect((screen.getByLabelText('排除响应状态码') as HTMLInputElement).value).toBe('')
    expect((screen.getByLabelText('请求体上限（字节）') as HTMLInputElement).value).toBe('100')
    expect((screen.getByLabelText('响应体上限（字节）') as HTMLInputElement).value).toBe('200')
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('编辑白名单后保存：名单以 on/off 提交', async () => {
    const user = userEvent.setup()
    await renderSection()
    mPatch.mockResolvedValue(
      detail({ ...values, allow_hosts: ['a.com', 'b.com'] }) as never,
    )
    await user.type(screen.getByLabelText('放行主机白名单'), '\nb.com')
    const save = screen.getByRole('button', { name: '保存' }) as HTMLButtonElement
    expect(save.disabled).toBe(false)
    await user.click(save)
    expect(mPatch).toHaveBeenCalledWith('proxy_filter', {
      allow_hosts: { on: ['b.com'], off: [] },
    })
  })

  it('状态码含非法项时保留原文并阻止整组保存，改正后才完整提交', async () => {
    const user = userEvent.setup()
    await renderSection()
    const input = screen.getByLabelText('排除响应状态码')
    const save = screen.getByRole('button', { name: '保存' })
    await user.type(input, '204, abc')
    expect(input).toHaveValue('204, abc')
    expect(input).toBeInvalid()
    expect(screen.getByRole('alert')).toHaveTextContent(/状态码/)
    expect(save).toBeDisabled()
    await user.click(save)
    expect(mPatch).not.toHaveBeenCalled()
    await user.clear(input)
    await user.type(input, '204, 304')
    expect(input).toBeValid()
    expect(screen.queryByRole('alert')).toBeNull()
    mPatch.mockResolvedValue(detail({ ...values, exclude_status_codes: [204, 304] }) as never)
    await user.click(save)
    expect(mPatch).toHaveBeenCalledWith('proxy_filter', { exclude_status_codes: { on: [204, 304], off: [] } })
  })

  it('只有非法状态码时也可放弃草稿', async () => {
    const user = userEvent.setup()
    await renderSection()
    const input = screen.getByLabelText('排除响应状态码')
    await user.type(input, 'abc')
    await user.click(screen.getByRole('button', { name: '放弃' }))
    expect(input).toHaveValue('')
    expect(input).toBeValid()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('请求体上限填 0 时保存禁用（非法值拦在保存前）', async () => {
    const user = userEvent.setup()
    await renderSection()
    const input = screen.getByLabelText('请求体上限（字节）') as HTMLInputElement
    await user.clear(input)
    await user.type(input, '0')
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(true)
  })
})
