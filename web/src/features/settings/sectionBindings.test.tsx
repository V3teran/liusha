import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { confirmAction } from '@/components/ui/confirm'
import type { SettingsDetail } from '@/api/types'
import type { SettingSection } from './useSettingSection'
import { SettingStatus, sectionProps } from './sectionBindings'

vi.mock('@/components/ui/confirm', () => ({ confirmAction: vi.fn() }))

const mConfirm = vi.mocked(confirmAction)

// 夹具按代理过滤组形状取子集
type Fixture = { max_request_body_bytes: number; allow_hosts: string[] }

const setOverride = {
  kind: 'set',
  default: ['a.com'],
  added: ['b.com'],
  removed: [],
  default_changed: false,
  matches_default: false,
} as never

function fakeSection(over: Partial<SettingSection<Fixture>> = {}): SettingSection<Fixture> {
  return {
    detail: null,
    draft: null,
    loading: false,
    error: '',
    saving: false,
    saved: false,
    isDirty: false,
    resetting: null,
    patch: vi.fn(),
    onSave: vi.fn(),
    discard: vi.fn(),
    resetField: vi.fn(),
    ...over,
  } as SettingSection<Fixture>
}

describe('SettingStatus 字段的自定义状态条', () => {
  beforeEach(() => {
    mConfirm.mockReset()
  })

  it('没有已加载的详情不渲染', () => {
    const { container } = render(<SettingStatus s={fakeSection()} field="allow_hosts" />)
    expect(container).toBeEmptyDOMElement()
  })

  it('字段已自定义时显示自定义状态', () => {
    const detail = {
      values: { allow_hosts: ['a.com', 'b.com'] },
      overrides: { allow_hosts: setOverride },
    } as unknown as SettingsDetail<Fixture>
    render(<SettingStatus s={fakeSection({ detail })} field="allow_hosts" />)
    expect(screen.getByText('已自定义')).toBeTruthy()
    expect(screen.getByText('相对出厂新增 1 项 · 删除 0 项')).toBeTruthy()
  })

  it('正在恢复该字段时按钮显示恢复中并禁用', () => {
    const detail = {
      values: { allow_hosts: ['a.com'] },
      overrides: { allow_hosts: setOverride },
    } as unknown as SettingsDetail<Fixture>
    render(<SettingStatus s={fakeSection({ detail, resetting: 'allow_hosts' })} field="allow_hosts" />)
    const btn = screen.getByRole('button', { name: '恢复中…' }) as HTMLButtonElement
    expect(btn.disabled).toBe(true)
  })

  it('点恢复出厂经确认后按字段恢复', async () => {
    const user = userEvent.setup()
    mConfirm.mockResolvedValue(true)
    const s = fakeSection({
      detail: {
        values: { allow_hosts: ['a.com'] },
        overrides: { allow_hosts: setOverride },
      } as unknown as SettingsDetail<Fixture>,
    })
    render(<SettingStatus s={s} field="allow_hosts" />)
    await user.click(screen.getByRole('button', { name: '恢复出厂' }))
    expect(mConfirm).toHaveBeenCalledWith(expect.objectContaining({ title: '恢复出厂' }))
    expect(s.resetField).toHaveBeenCalledWith('allow_hosts')
  })

  it('确认取消不恢复', async () => {
    const user = userEvent.setup()
    mConfirm.mockResolvedValue(false)
    const s = fakeSection({
      detail: {
        values: { allow_hosts: ['a.com'] },
        overrides: { allow_hosts: setOverride },
      } as unknown as SettingsDetail<Fixture>,
    })
    render(<SettingStatus s={s} field="allow_hosts" />)
    await user.click(screen.getByRole('button', { name: '恢复出厂' }))
    expect(s.resetField).not.toHaveBeenCalled()
  })
})

describe('sectionProps 分区卡通用属性', () => {
  beforeEach(() => {
    mConfirm.mockReset()
  })

  // 「全部恢复出厂」入口只在有自定义项时渲染，借一份带自定义的详情把它带出来
  function customizedDetail(): Partial<SettingSection<Fixture>> {
    return {
      detail: {
        values: {},
        overrides: { allow_hosts: setOverride },
      } as unknown as SettingsDetail<Fixture>,
    }
  }

  it('加载、保存、错误、脏标记与放弃原样透传', () => {
    const s = fakeSection({ loading: true, saving: true, error: '加载失败', isDirty: true })
    const p = sectionProps(s)
    expect(p.loading).toBe(true)
    expect(p.saving).toBe(true)
    expect(p.error).toBe('加载失败')
    expect(p.isDirty).toBe(true)
    expect(p.onDiscard).toBe(s.discard)
    p.onSave()
    expect(s.onSave).toHaveBeenCalled()
  })

  it('已自定义项数取详情里的字段数，没有详情时为 0', () => {
    const withOverrides = fakeSection({
      detail: {
        values: {},
        overrides: { allow_hosts: setOverride, max_request_body_bytes: { kind: 'replace' } as never },
      } as unknown as SettingsDetail<Fixture>,
    })
    expect(sectionProps(withOverrides).customizedCount).toBe(2)
    expect(sectionProps(fakeSection()).customizedCount).toBe(0)
  })

  it('整组恢复中 resettingAll 为真，单字段恢复不算', () => {
    expect(sectionProps(fakeSection({ resetting: 'all' })).resettingAll).toBe(true)
    expect(sectionProps(fakeSection({ resetting: 'allow_hosts' })).resettingAll).toBe(false)
  })

  it('全部恢复出厂经确认后整组恢复', async () => {
    const user = userEvent.setup()
    mConfirm.mockResolvedValue(true)
    const s = fakeSection(customizedDetail())
    const p = sectionProps(s)
    await user.click(render(<SettingsSectionHost {...p} />).getByRole('button', { name: '全部恢复出厂' }))
    expect(mConfirm).toHaveBeenCalledWith(expect.objectContaining({ title: '全部恢复出厂' }))
    expect(s.resetField).toHaveBeenCalledWith()
  })

  it('确认取消不整组恢复', async () => {
    const user = userEvent.setup()
    mConfirm.mockResolvedValue(false)
    const s = fakeSection(customizedDetail())
    await user.click(render(<SettingsSectionHost {...sectionProps(s)} />).getByRole('button', { name: '全部恢复出厂' }))
    expect(s.resetField).not.toHaveBeenCalled()
  })
})

// sectionProps 的 onResetAll 是给 SettingsSection 的：借真实分区卡点那个入口
import { SettingsSection } from './SettingsSection'

function SettingsSectionHost(p: ReturnType<typeof sectionProps<Fixture>>) {
  return (
    <SettingsSection title="代理流量过滤规则" {...p}>
      <p>表单体</p>
    </SettingsSection>
  )
}
