import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactElement } from 'react'
import { describe, expect, it, vi } from 'vitest'
import type { TaskFilters } from '@/api/types'
import { TaskFilterBar } from './TaskFilterBar'

const wrapper = (children: ReactElement) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}

const filters = (over: Partial<TaskFilters> = {}): TaskFilters =>
  ({ task: '', conversation: '', source: '', status: '', search: '', since: '', until: '', ...over }) as TaskFilters

const renderBar = (over: Partial<Parameters<typeof TaskFilterBar>[0]> = {}) => {
  const props = {
    filters: filters(),
    onChange: vi.fn(),
    onReset: vi.fn(),
    onRefresh: vi.fn(),
    ...over,
  }
  render(wrapper(<TaskFilterBar {...props} />))
  return props
}

describe('TaskFilterBar 任务筛选栏', () => {
  it('来源与状态下拉改动即交回调（整份筛选带着其余字段）', async () => {
    const user = userEvent.setup()
    const props = renderBar({ filters: filters({ search: '注入' }) })

    await user.selectOptions(screen.getByLabelText('按状态筛选'), 'active')
    expect(props.onChange).toHaveBeenLastCalledWith(expect.objectContaining({ status: 'active', search: '注入' }))

    await user.selectOptions(screen.getByLabelText('按来源筛选'), 'proxy')
    expect(props.onChange).toHaveBeenLastCalledWith(expect.objectContaining({ source: 'proxy', status: '' }))
  })

  it('从别的页面带着范围跳来时显示范围芯片，可单独清除', async () => {
    const user = userEvent.setup()
    const props = renderBar({ filters: filters({ task: 't9' }) })
    expect(screen.getByText(/任务/)).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: /清除/ }))
    expect(props.onChange).toHaveBeenLastCalledWith(expect.objectContaining({ task: '' }))
  })

  it('有筛选生效时出现清空筛选；onReset 交给宿主', async () => {
    const user = userEvent.setup()
    const props = renderBar({ filters: filters({ status: 'active' }) })
    await user.click(screen.getByRole('button', { name: /清空筛选/ }))
    expect(props.onReset).toHaveBeenCalledOnce()
  })

  it('未提交的搜索草稿也能一键清空', async () => {
    const user = userEvent.setup({ delay: null })
    const props = renderBar()
    const input = screen.getByRole('textbox', { name: '搜索目标或批次名' })
    await user.type(input, '草稿')
    await user.click(screen.getByRole('button', { name: '清空筛选' }))
    expect(input).toHaveValue('')
    expect(props.onChange).not.toHaveBeenCalled()
  })

  it('无筛选生效时没有清空筛选', () => {
    renderBar()
    expect(screen.queryByRole('button', { name: /清空筛选/ })).not.toBeInTheDocument()
  })
})
