import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { controlTask } from '@/api/tasks'
import type { TaskSummary } from '@/api/types'

vi.mock('@/api/tasks', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/api/tasks')>()),
  controlTask: vi.fn(),
}))
vi.mock('@/components/ui/toast', () => ({ toast: { success: vi.fn(), error: vi.fn() } }))

import { TaskTable } from './TaskTable'
import { toast } from '@/components/ui/toast'

const task = (over: Partial<TaskSummary> = {}): TaskSummary =>
  ({
    id: 't1', status: 'active', paused: false, goal: '对登录页做注入测试', source: 'manual', scheduled: false,
    assignment_title: '批次', assignment_index: 1, assignment_total: 1, findings_by_severity: {},
    round_count: 3, tokens_in: 10, tokens_out: 20, created_at: '2026-12-27T00:00:00Z', pending_approvals: 0,
    ...over,
  }) as TaskSummary

const renderTable = (rows = [task()], onOperated = vi.fn()) => {
  const onRowClick = vi.fn()
  render(<TaskTable rows={rows} loading={false} hasFilter={false} offset={0} selectedId={null} onRowClick={onRowClick} onOperated={onOperated} />)
  return { onOperated, onRowClick }
}

describe('TaskTable 任务表', () => {
  beforeEach(() => {
    vi.mocked(controlTask).mockReset()
    vi.mocked(controlTask).mockResolvedValue(undefined as never)
  })

  it('行点击选中任务', async () => {
    const user = userEvent.setup()
    const { onRowClick } = renderTable()
    await user.click(screen.getByRole('row', { name: /对登录页做注入测试/ }))
    expect(onRowClick).toHaveBeenCalledWith(expect.objectContaining({ id: 't1' }))
  })

  it('暂停可逆，直接执行并刷新列表', async () => {
    const user = userEvent.setup()
    const { onOperated } = renderTable()
    await user.click(screen.getByRole('button', { name: '暂停任务' }))
    expect(vi.mocked(controlTask)).toHaveBeenCalledWith('t1', 'pause')
    await waitFor(() => expect(onOperated).toHaveBeenCalledOnce())
  })

  it('停止不可逆，先过确认弹层：取消不动手，确认才停', async () => {
    const user = userEvent.setup()
    renderTable()
    await user.click(screen.getByRole('button', { name: '停止任务' }))
    expect(vi.mocked(controlTask)).not.toHaveBeenCalled()
    expect(screen.getByText(/将落终态，进行中的智能体立即退出/)).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: /取消/ }))
    expect(vi.mocked(controlTask)).not.toHaveBeenCalled()

    await user.click(screen.getByRole('button', { name: '停止任务' }))
    await user.click(screen.getByRole('button', { name: '确认停止' }))
    expect(vi.mocked(controlTask)).toHaveBeenCalledWith('t1', 'stop')
  })

  it('控制失败时给出错误提示，不崩表', async () => {
    const user = userEvent.setup()
    vi.mocked(controlTask).mockRejectedValueOnce(new Error('任务已结束'))
    renderTable()
    await user.click(screen.getByRole('button', { name: '暂停任务' }))
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith('任务已结束'))
  })

  it('已结束的行没有操作钮', () => {
    renderTable([task({ status: 'completed' })])
    expect(screen.queryByRole('button', { name: '暂停任务' })).not.toBeInTheDocument()
  })

  it('空表给空态与下发指引，不显示空筛选招呼', () => {
    render(<TaskTable rows={[]} loading={false} hasFilter={false} offset={0} selectedId={null} onRowClick={vi.fn()} />)
    expect(screen.getByText('点击「新建任务」下发，或在会话中描述目标发起。')).toBeInTheDocument()
  })
})
