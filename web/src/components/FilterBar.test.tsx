import { act, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { FilterBar } from './FilterBar'
import { SearchInput } from './SearchInput'

describe('FilterBar', () => {
  it('渲染筛选控件与右侧附属区（分页）', () => {
    render(
      <FilterBar trailing={<span>分页器</span>} canReset={false} onReset={() => {}}>
        <input aria-label="搜索" />
      </FilterBar>,
    )
    expect(screen.getByLabelText('搜索')).toBeInTheDocument()
    expect(screen.getByText('分页器')).toBeInTheDocument()
  })

  it('无生效筛选时不显示「清空筛选」', () => {
    render(
      <FilterBar onReset={() => {}} canReset={false}>
        <input aria-label="搜索" />
      </FilterBar>,
    )
    expect(screen.queryByRole('button', { name: '清空筛选' })).toBeNull()
  })

  it('有生效筛选时显示「清空筛选」，点击回调 onReset', () => {
    const onReset = vi.fn()
    render(
      <FilterBar onReset={onReset} canReset>
        <input aria-label="搜索" />
      </FilterBar>,
    )
    fireEvent.click(screen.getByRole('button', { name: '清空筛选' }))
    expect(onReset).toHaveBeenCalledTimes(1)
  })

  it('仅在内容溢出时让键盘先聚焦筛选栏，能放下后直接进入控件', async ({ onTestFinished }) => {
    const user = userEvent.setup()
    let resize!: () => void
    vi.stubGlobal('ResizeObserver', class {
      constructor(callback: () => void) { resize = callback }
      observe() {}
      disconnect() {}
    })
    onTestFinished(() => { vi.unstubAllGlobals() })
    render(
      <FilterBar canReset={false} onReset={() => {}}>
        <input aria-label="搜索" />
      </FilterBar>,
    )
    const bar = screen.getByRole('search', { name: '筛选' })
    const input = screen.getByRole('textbox', { name: '搜索' })
    Object.defineProperty(bar, 'clientHeight', { value: 56 })
    Object.defineProperty(bar, 'scrollHeight', { value: 120, writable: true })
    act(resize)
    await user.tab()
    expect(bar).toHaveFocus()
    await user.tab()
    expect(input).toHaveFocus()

    Object.defineProperty(bar, 'scrollHeight', { value: 56 })
    act(resize)
    await user.tab({ shift: true })
    expect(bar).not.toHaveFocus()
  })

  it('以 search 地标暴露给辅助技术', () => {
    render(
      <FilterBar label="任务筛选" canReset={false} onReset={() => {}}>
        <input aria-label="搜索" />
      </FilterBar>,
    )
    expect(screen.getByRole('search', { name: '任务筛选' })).toBeInTheDocument()
  })

  // 同一处只有一种清空方式：栏内的搜索框交给「清空筛选」，独立使用的搜索框自带清空钮。
  it('栏内的搜索框不带清空钮，独立的搜索框有内容时带', () => {
    const onChange = vi.fn()
    const { unmount } = render(
      <FilterBar canReset onReset={() => {}}>
        <SearchInput value="甲" onChange={onChange} />
      </FilterBar>,
    )
    expect(screen.queryByRole('button', { name: '清空搜索' })).toBeNull()
    unmount()

    render(<SearchInput value="甲" onChange={onChange} />)
    fireEvent.click(screen.getByRole('button', { name: '清空搜索' }))
    expect(onChange).toHaveBeenCalledWith('')
  })
})
