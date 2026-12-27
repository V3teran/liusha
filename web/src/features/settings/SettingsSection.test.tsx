import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { SettingsSection } from './SettingsSection'

type Props = Parameters<typeof SettingsSection>[0]

function base(over: Partial<Props> = {}): Props {
  return {
    title: '工具运行时',
    loading: false,
    error: '',
    saving: false,
    saved: false,
    isDirty: false,
    onSave: vi.fn(),
    children: <p>表单体</p>,
    ...over,
  }
}

describe('SettingsSection 分区卡', () => {
  it('加载中只显示占位，不出表单体与保存条', () => {
    render(<SettingsSection {...base({ loading: true })} />)
    expect(screen.getByRole('region', { name: '工具运行时' })).toBeTruthy()
    expect(screen.queryByText('表单体')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '保存' })).not.toBeInTheDocument()
  })

  it('没有未保存改动时保存钮禁用，不出现放弃与恢复出厂入口', () => {
    render(<SettingsSection {...base({ onDiscard: vi.fn() })} />)
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(true)
    expect(screen.queryByRole('button', { name: '放弃' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '全部恢复出厂' })).not.toBeInTheDocument()
  })

  it('有未保存改动时出现提示与放弃钮，保存启用并可回调', async () => {
    const user = userEvent.setup()
    const props = base({ isDirty: true, onDiscard: vi.fn() })
    render(<SettingsSection {...props} />)
    expect(screen.getByText('有未保存改动')).toBeTruthy()
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(false)
    await user.click(screen.getByRole('button', { name: '保存' }))
    await user.click(screen.getByRole('button', { name: '放弃' }))
    expect(props.onSave).toHaveBeenCalled()
    expect(props.onDiscard).toHaveBeenCalled()
  })

  it('保存中按钮写保存中…，保存与放弃都禁用', () => {
    render(<SettingsSection {...base({ saving: true, isDirty: true, onDiscard: vi.fn() })} />)
    expect(screen.getByRole('button', { name: '保存中…' })).toBeTruthy()
    expect((screen.getByRole('button', { name: '保存中…' }) as HTMLButtonElement).disabled).toBe(true)
    expect((screen.getByRole('button', { name: '放弃' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('表单校验未过时保存钮禁用', () => {
    render(<SettingsSection {...base({ isDirty: true, saveDisabled: true })} />)
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('保存成功且无未保存改动时显示已保存并生效', () => {
    render(<SettingsSection {...base({ saved: true })} />)
    expect(screen.getByText('已保存并生效')).toBeTruthy()
    expect(screen.queryByText('有未保存改动')).not.toBeInTheDocument()
  })

  it('出错时显示错误文本，不显示未保存提示与已保存标记', () => {
    render(<SettingsSection {...base({ error: '保存失败：服务返回 500', isDirty: true, saved: true })} />)
    expect(screen.getByText('保存失败：服务返回 500')).toBeTruthy()
    expect(screen.queryByText('有未保存改动')).not.toBeInTheDocument()
    expect(screen.queryByText('已保存并生效')).not.toBeInTheDocument()
  })

  it('有自定义项且传了全部恢复出厂时显示计数与入口，点击回调', async () => {
    const user = userEvent.setup()
    const onResetAll = vi.fn()
    render(<SettingsSection {...base({ onResetAll, customizedCount: 2 })} />)
    expect(screen.getByText('已自定义 2 项')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '全部恢复出厂' }))
    expect(onResetAll).toHaveBeenCalled()
  })

  it('整组恢复进行中或保存中时恢复出厂入口禁用', () => {
    const { rerender } = render(<SettingsSection {...base({ onResetAll: vi.fn(), customizedCount: 1, resettingAll: true })} />)
    expect((screen.getByRole('button', { name: '全部恢复出厂' }) as HTMLButtonElement).disabled).toBe(true)
    rerender(<SettingsSection {...base({ onResetAll: vi.fn(), customizedCount: 1, saving: true })} />)
    expect((screen.getByRole('button', { name: '全部恢复出厂' }) as HTMLButtonElement).disabled).toBe(true)
  })
})
