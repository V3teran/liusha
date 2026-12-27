import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { FieldOverride } from '@/api/types'
import { OverrideStatus } from './OverrideStatus'

function replaceState(over: Partial<FieldOverride> = {}): FieldOverride {
  return {
    kind: 'replace',
    default: '出厂值',
    baseline: '出厂值',
    default_changed: false,
    matches_default: false,
    ...over,
  }
}

describe('OverrideStatus 字段的自定义状态条', () => {
  it('未自定义的字段什么都不渲染', () => {
    const { container } = render(<OverrideStatus state={undefined} current="x" />)
    expect(container).toBeEmptyDOMElement()
  })

  it('名单字段显示新增与删除的项数，且没有对比出厂', () => {
    render(
      <OverrideStatus
        state={{ kind: 'set', default: ['a'], added: ['b', 'c'], removed: ['a'] } as unknown as FieldOverride}
        current={['b', 'c']}
      />,
    )
    expect(screen.getByText('已自定义')).toBeTruthy()
    expect(screen.getByText('相对出厂新增 2 项 · 删除 1 项')).toBeTruthy()
    expect(screen.queryByRole('button', { name: '对比出厂' })).not.toBeInTheDocument()
  })

  it('出厂已更新时高亮提示', () => {
    render(<OverrideStatus state={replaceState({ default_changed: true, default: '新版出厂' })} current="我的值" />)
    expect(screen.getByText('出厂已更新')).toBeTruthy()
  })

  it('基线未知（升级前的修改）时单独说明', () => {
    render(<OverrideStatus state={replaceState({ baseline: null })} current="我的值" />)
    expect(screen.getByText('升级前的修改')).toBeTruthy()
    expect(screen.queryByText('出厂已更新')).not.toBeInTheDocument()
  })

  it('新增项引用了已下线的东西时列出失效项', () => {
    render(
      <OverrideStatus
        state={{ kind: 'set', default: ['a'], added: ['b', 'gone_tool'], removed: [], stale: ['gone_tool'] } as unknown as FieldOverride}
        current={['b']}
      />,
    )
    expect(screen.getByText('已失效：gone_tool')).toBeTruthy()
  })

  it('整值字段可展开对比出厂：给出当前出厂值与你的值', async () => {
    const user = userEvent.setup()
    render(<OverrideStatus state={replaceState()} current="我的值" />)
    const toggle = screen.getByRole('button', { name: '对比出厂' })
    expect(toggle.getAttribute('aria-expanded')).toBe('false')
    await user.click(toggle)
    expect(screen.getByText('当前出厂值')).toBeTruthy()
    expect(screen.getByText('你的值')).toBeTruthy()
    expect(screen.getByText('我的值')).toBeTruthy()
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
    expect(screen.getByRole('button', { name: '收起对比' })).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '收起对比' }))
    expect(screen.queryByText('你的值')).not.toBeInTheDocument()
  })

  it('出厂已更新且基线已知时对比里还给出你修改时的出厂值', async () => {
    const user = userEvent.setup()
    render(
      <OverrideStatus
        state={replaceState({ default_changed: true, default: '新版出厂', baseline: '旧版出厂' })}
        current="我的值"
      />,
    )
    await user.click(screen.getByRole('button', { name: '对比出厂' }))
    expect(screen.getByText('你修改时的出厂值')).toBeTruthy()
    expect(screen.getByText('旧版出厂')).toBeTruthy()
  })

  it('恢复出厂：闲置显示恢复出厂可点击，忙碌时显示恢复中并禁用', async () => {
    const user = userEvent.setup()
    const onReset = vi.fn()
    const { rerender } = render(<OverrideStatus state={replaceState()} current="v" onReset={onReset} />)
    await user.click(screen.getByRole('button', { name: '恢复出厂' }))
    expect(onReset).toHaveBeenCalled()
    rerender(<OverrideStatus state={replaceState()} current="v" onReset={onReset} busy />)
    const btn = screen.getByRole('button', { name: '恢复中…' }) as HTMLButtonElement
    expect(btn.disabled).toBe(true)
  })

  it('长文本对比逐行呈现增删行', async () => {
    const user = userEvent.setup()
    render(
      <OverrideStatus
        state={replaceState({ default: '第一行\n第二行' })}
        current={'第一行\n改过的第二行'}
        long
      />,
    )
    await user.click(screen.getByRole('button', { name: '对比出厂' }))
    expect(screen.getByLabelText('你的版本相对当前出厂')).toBeTruthy()
    // 出厂未更新时只有你的版本相对当前出厂一份对比
    expect(screen.queryByLabelText('出厂的变化（你修改时 → 现在）')).not.toBeInTheDocument()
    const pre = screen.getByLabelText('你的版本相对当前出厂').querySelector('pre') as HTMLElement
    expect(pre.textContent).toContain('− 第二行')
    expect(pre.textContent).toContain('+ 改过的第二行')
  })

  it('长文本对比无差异时写明无差异', async () => {
    const user = userEvent.setup()
    render(<OverrideStatus state={replaceState({ default: '同一行' })} current="同一行" long />)
    await user.click(screen.getByRole('button', { name: '对比出厂' }))
    expect(screen.getByText('无差异')).toBeTruthy()
  })

  it('名单值在对比里逐项列出，空名单写（空）', async () => {
    const user = userEvent.setup()
    render(<OverrideStatus state={replaceState({ default: ['a', 'b'] })} current={[]} />)
    await user.click(screen.getByRole('button', { name: '对比出厂' }))
    expect(screen.getByText('a, b')).toBeTruthy()
    expect(screen.getByText('（空）')).toBeTruthy()
  })
})
