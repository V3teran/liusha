import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import type { ModelCallFilters } from '@/api/types'
import { ModelCallFilterBar } from './ModelCallFilterBar'

// ScopeChip 读范围名要走任务/会话查询，这里只关心筛选栏怎么用它：打桩成一个固定名字。
vi.mock('@/features/relations/useScopeLabel', () => ({ useScopeLabel: () => '任务：探测内网入口' }))

const EMPTY: ModelCallFilters = { role: '', model: '', onlyErr: false, start: '', end: '' }

function renderBar(over: Partial<Parameters<typeof ModelCallFilterBar>[0]> = {}) {
  const props = {
    filters: { ...EMPTY } as ModelCallFilters,
    roles: ['planner', 'executor'],
    models: ['gpt-5', 'glm-5'],
    search: '',
    onSearchChange: vi.fn(),
    onChange: vi.fn(),
    onReset: vi.fn(),
    onRefresh: vi.fn(),
    ...over,
  }
  render(<ModelCallFilterBar {...props} />)
  return props
}

describe('ModelCallFilterBar 枚举筛选', () => {
  it('角色下拉选项是中文显示名，选中即上报合并后的筛选', async () => {
    const user = userEvent.setup()
    const props = renderBar()
    const roleSelect = screen.getByRole('combobox', { name: '按角色筛选' })
    const options = roleSelect.querySelectorAll('option')
    expect(Array.from(options).map((o) => o.textContent)).toEqual(['全部角色', '规划', '执行'])

    await user.selectOptions(roleSelect, 'planner')
    expect(props.onChange).toHaveBeenCalledWith({ ...EMPTY, role: 'planner' })
  })

  it('模型下拉选中即上报；「仅错误」勾选上报 true', async () => {
    const user = userEvent.setup()
    const props = renderBar()
    await user.selectOptions(screen.getByRole('combobox', { name: '按模型筛选' }), 'glm-5')
    expect(props.onChange).toHaveBeenCalledWith({ ...EMPTY, model: 'glm-5' })

    await user.click(screen.getByRole('checkbox', { name: '仅错误' }))
    expect(props.onChange).toHaveBeenCalledWith({ ...EMPTY, onlyErr: true })
  })
})

describe('ModelCallFilterBar 范围与清空', () => {
  it('从别的页面跳来时显示范围标记，清除时 task 与 conversation 一并清空', async () => {
    const user = userEvent.setup()
    const props = renderBar({ filters: { ...EMPTY, task: 't-1' } })
    expect(screen.getByText('任务：探测内网入口')).toBeTruthy()

    await user.click(screen.getByRole('button', { name: /清除范围/ }))
    expect(props.onChange).toHaveBeenCalledWith({ ...EMPTY, task: '', conversation: '' })
  })

  it('清空筛选只在有东西可清时出现，点击交给 onReset', async () => {
    const user = userEvent.setup()
    const props = renderBar({ filters: { ...EMPTY, role: 'planner' } })
    await user.click(screen.getByRole('button', { name: /清空筛选/ }))
    expect(props.onReset).toHaveBeenCalledTimes(1)

    // 什么都没筛（也没搜索词）时没有可清的东西，「清空筛选」不出现
    cleanup()
    renderBar()
    expect(screen.queryByRole('button', { name: /清空筛选/ })).not.toBeInTheDocument()
  })
})

describe('ModelCallFilterBar 搜索框', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())

  it('搜索词停顿后才上报（不逐键发请求）；清空立即上报', () => {
    const props = {
      filters: { ...EMPTY } as ModelCallFilters,
      roles: ['planner'],
      models: ['gpt-5'],
      search: '',
      onSearchChange: vi.fn(),
      onChange: vi.fn(),
      onReset: vi.fn(),
      onRefresh: vi.fn(),
    }
    const view = render(<ModelCallFilterBar {...props} />)
    const input = screen.getByRole('textbox', { name: '按任务、会话或批次 ID 搜索' })

    fireEvent.change(input, { target: { value: 'abc' } })
    expect(props.onSearchChange).not.toHaveBeenCalled()

    act(() => vi.advanceTimersByTime(300))
    expect(props.onSearchChange).toHaveBeenCalledWith('abc')

    // 上层采纳了这个词（rerender 模拟页面把 search 收下后再传回来），此时清空才是「生效中的词被清掉」
    view.rerender(<ModelCallFilterBar {...props} search="abc" />)
    // 清空是明确的意图，立即上报，不等防抖这一拍
    fireEvent.change(input, { target: { value: '' } })
    expect(props.onSearchChange).toHaveBeenLastCalledWith('')
    act(() => vi.advanceTimersByTime(300))
    expect(props.onSearchChange).toHaveBeenLastCalledWith('')
  })

  it('只有草稿时也能清空，不会在防抖后重新搜索', () => {
    const props = renderBar()
    const input = screen.getByRole('textbox', { name: /按任务/ })
    fireEvent.change(input, { target: { value: 'draft' } })
    fireEvent.click(screen.getByRole('button', { name: '清空筛选' }))
    act(() => vi.advanceTimersByTime(300))
    expect(input).toHaveValue('')
    expect(props.onSearchChange).not.toHaveBeenCalled()
  })

  it('回车立即上报；刷新钮按当前的词重取', () => {
    const props = renderBar()
    const input = screen.getByRole('textbox', { name: '按任务、会话或批次 ID 搜索' })

    fireEvent.change(input, { target: { value: 'k' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(props.onSearchChange).toHaveBeenCalledWith('k')

    fireEvent.click(screen.getByRole('button', { name: '刷新' }))
    expect(props.onRefresh).toHaveBeenCalledTimes(1)
  })
})
