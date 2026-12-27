import { describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { ApprovalItem } from '@/api/governance'
import { ApprovalRow } from './ApprovalRow'

function item(over: Partial<ApprovalItem> = {}): ApprovalItem {
  return {
    id: 'ap-1',
    task_id: 't-1',
    node_id: 'n-1',
    requested_by: 'executor',
    rule_code: 'H1',
    rule_name: '删除类请求',
    reason: '比中 H1「删除类请求」',
    status: 'pending',
    note: '',
    created_at: '',
    task_goal: '清理靶机数据',
    task_active: true,
    task_source: 'direct',
    conversation_id: 'c-1',
    instruction: '删除临时目录',
    ...over,
  }
}

function renderRow(a: ApprovalItem, over: { selectable?: boolean; checked?: boolean; onCheck?: (on: boolean) => void } = {}) {
  const props = { approval: a, selectable: true, checked: false, onCheck: vi.fn(), ...over }
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <ApprovalRow {...props} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return props
}

describe('审批行', () => {
  it('待批准且任务进行中的审批才有勾选框：勾选状态与点击都报给调用方', async () => {
    const user = userEvent.setup()
    const props = renderRow(item(), { checked: true })
    const box = screen.getByRole('checkbox', { name: '选中审批 H1：删除临时目录' })
    expect(box).toBeChecked()
    await user.click(box)
    expect(props.onCheck).toHaveBeenCalledWith(false)
  })

  it('勾选框的说明用动作，没有动作的评估者申请用它在验证的假设，再没有用任务目标', () => {
    renderRow(item({ id: 'ap-e', requested_by: 'evaluator', instruction: undefined, statement: '目录里还有测试文件' }))
    expect(screen.getByRole('checkbox', { name: '选中审批 H1：目录里还有测试文件' })).toBeInTheDocument()

    renderRow(item({ id: 'ap-2', instruction: undefined, statement: undefined }))
    expect(screen.getByRole('checkbox', { name: '选中审批 H1：清理靶机数据' })).toBeInTheDocument()
  })

  it('已批准的与任务已结束的不可再选：即使页签可勾也没有勾选框', () => {
    renderRow(item({ status: 'approved', decided_by: 'user:admin' }))
    expect(screen.queryByRole('checkbox')).toBeNull()

    renderRow(item({ task_active: false }))
    expect(screen.queryByRole('checkbox')).toBeNull()
    expect(screen.getByText('任务已结束')).toBeInTheDocument()
  })

  it('页签本身不可勾（全部页签）时同样没有勾选框，卡片照常展示', () => {
    renderRow(item(), { selectable: false })
    expect(screen.queryByRole('checkbox')).toBeNull()
    expect(screen.getByText('H1「删除类请求」')).toBeInTheDocument()
    expect(screen.getByText('待批准')).toBeInTheDocument()
    expect(screen.getByText('拦下了执行者')).toBeInTheDocument()
  })
})
