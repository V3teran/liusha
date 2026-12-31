import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { AgentActivity, ThreadView } from './threadRows'
import { ThreadFilter } from './ThreadFilter'

const agents: AgentActivity[] = [
  { name: 'planner', count: 3, toolCalls: 5 },
  { name: 'executor', count: 12, toolCalls: 40 },
]
const names = new Map([['executor', '执行者']])

function renderFilter(over: Partial<Parameters<typeof ThreadFilter>[0]> = {}) {
  const props = {
    view: 'all' as ThreadView,
    onViewChange: vi.fn(),
    names,
    agents,
    value: [] as string[],
    onChange: vi.fn(),
    ...over,
  }
  render(<ThreadFilter {...props} />)
  return props
}

describe('ThreadFilter 按视图和智能体筛选', () => {
  it('四个视图可切换，当前视图的按钮按下', async () => {
    const user = userEvent.setup()
    const props = renderFilter({ view: 'work' })
    expect(screen.getByRole('button', { name: '工作' }).getAttribute('aria-pressed')).toBe('true')
    expect(screen.getByRole('button', { name: '全部' }).getAttribute('aria-pressed')).toBe('false')

    await user.click(screen.getByRole('button', { name: '结果与结局' }))
    expect(props.onViewChange).toHaveBeenCalledWith('results')
  })

  it('胶囊显示人定的显示名与两个数；点击选中与取消', async () => {
    const user = userEvent.setup()
    const props = renderFilter({ value: ['planner'] })
    // 名单里没给规划者的显示名，落回身份档案的叫法（规划）
    const planner = screen.getByRole('button', { name: /规划/ })
    const executor = screen.getByRole('button', { name: /执行者/ })
    expect(planner.getAttribute('aria-pressed')).toBe('true')
    expect(executor.getAttribute('aria-pressed')).toBe('false')
    expect(planner.textContent).toContain('规划')
    expect(executor.getAttribute('title')).toBe('执行者：12 条，工具调用 40 次')

    await user.click(executor)
    expect(props.onChange).toHaveBeenCalledWith(['planner', 'executor'])
    await user.click(planner)
    expect(props.onChange).toHaveBeenCalledWith([])
  })

  it('清空筛选：视图回「全部」并清掉选中的智能体', async () => {
    const user = userEvent.setup()
    const props = renderFilter({ view: 'discussion', value: ['executor'] })
    await user.click(screen.getByRole('button', { name: /清空筛选/ }))
    expect(props.onViewChange).toHaveBeenCalledWith('all')
    expect(props.onChange).toHaveBeenCalledWith([])
  })

  it('清空筛选只在有东西可清时出现（all 视图且无选中则没有）', () => {
    renderFilter({ view: 'all', value: [] })
    expect(screen.queryByRole('button', { name: /清空筛选/ })).not.toBeInTheDocument()
  })
})
