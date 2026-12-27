import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { Scope } from './scope'
import { ScopeChip } from './ScopeChip'
import { useScopeLabel } from './useScopeLabel'

// 范围名来自 useScopeLabel：打桩成可注入的假取值（名字未取到时返回 undefined）。
vi.mock('./useScopeLabel', () => ({
  useScopeLabel: vi.fn(() => undefined),
}))

const mockLabel = useScopeLabel as unknown as ReturnType<typeof vi.fn>

const scope: Scope = { kind: 'task', id: 't1' }

describe('ScopeChip', () => {
  it('显示范围名，悬停 title 同文案', () => {
    mockLabel.mockReturnValue('任务：扫描目标')
    render(<ScopeChip scope={scope} onClear={vi.fn()} />)
    const chip = screen.getByTitle('任务：扫描目标')
    expect(chip.textContent).toBe('任务：扫描目标')
    expect(screen.getByRole('button', { name: '清除范围（任务：扫描目标），显示全部' })).toBeTruthy()
  })

  it('名字还没取到时显示占位，不空着', () => {
    mockLabel.mockReturnValue(undefined)
    render(<ScopeChip scope={scope} onClear={vi.fn()} />)
    expect(screen.getByTitle('任务：…')).toBeTruthy()
    expect(screen.getByRole('button', { name: '清除范围（任务：…），显示全部' })).toBeTruthy()
  })

  it('会话范围占位写「会话：…」', () => {
    mockLabel.mockReturnValue(undefined)
    render(<ScopeChip scope={{ kind: 'conversation', id: 'c1' }} onClear={vi.fn()} />)
    expect(screen.getByTitle('会话：…')).toBeTruthy()
  })

  it('点清除按钮回调 onClear', async () => {
    const user = userEvent.setup()
    const onClear = vi.fn()
    mockLabel.mockReturnValue('会话：对话标题')
    render(<ScopeChip scope={{ kind: 'conversation', id: 'c1' }} onClear={onClear} />)
    await user.click(screen.getByRole('button', { name: '清除范围（会话：对话标题），显示全部' }))
    expect(onClear).toHaveBeenCalledTimes(1)
  })
})
