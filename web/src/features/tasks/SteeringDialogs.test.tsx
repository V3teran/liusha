import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactElement } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { adjustTaskGoal, assignTaskAction } from '@/api/tasks'
import type { TaskSummary } from '@/api/types'
import { AdjustGoalDialog, AssignActionDialog } from './SteeringDialogs'

vi.mock('@/api/tasks', () => ({ adjustTaskGoal: vi.fn(), assignTaskAction: vi.fn() }))

const task = (goal = '对登录页做注入测试'): TaskSummary =>
  ({ id: 't1', goal, status: 'active' }) as TaskSummary

const wrapper = (children: ReactElement) => {
  const client = new QueryClient()
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}

describe('AdjustGoalDialog 调整目标', () => {
  beforeEach(() => {
    vi.mocked(adjustTaskGoal).mockReset()
    vi.mocked(adjustTaskGoal).mockResolvedValue(undefined as never)
  })

  it('没打开时不渲染', () => {
    render(wrapper(<AdjustGoalDialog task={task()} open={false} onOpenChange={vi.fn()} />))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('打开预填当前目标；与原目标相同或清空时不能提交', async () => {
    const user = userEvent.setup()
    render(wrapper(<AdjustGoalDialog task={task()} open onOpenChange={vi.fn()} />))
    const textarea = screen.getByLabelText('任务目标') as HTMLTextAreaElement
    expect(textarea.value).toBe('对登录页做注入测试')

    const save = screen.getByRole('button', { name: '保存目标' })
    expect(save).toBeDisabled() // 没改不能提交

    await user.clear(textarea)
    expect(save).toBeDisabled() // 清空也不能提交
  })

  it('改成新目标后提交：交回去掉首尾空白的新目标，成功即收起弹层', async () => {
    const user = userEvent.setup()
    const onOpenChange = vi.fn()
    render(wrapper(<AdjustGoalDialog task={task()} open onOpenChange={onOpenChange} />))
    await user.type(screen.getByLabelText('任务目标'), '，再覆盖找回密码页')
    await user.click(screen.getByRole('button', { name: '保存目标' }))
    expect(vi.mocked(adjustTaskGoal)).toHaveBeenCalledWith('t1', '对登录页做注入测试，再覆盖找回密码页')
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false))
  })
})

describe('AssignActionDialog 指派动作', () => {
  beforeEach(() => {
    vi.mocked(assignTaskAction).mockReset()
    vi.mocked(assignTaskAction).mockResolvedValue(undefined as never)
  })

  it('空指令不能提交；填写后提交交回去掉首尾空白的指令', async () => {
    const user = userEvent.setup()
    const onOpenChange = vi.fn()
    render(wrapper(<AssignActionDialog task={task()} open onOpenChange={onOpenChange} />))
    const instruction = screen.getByLabelText('指令')
    expect(screen.getByRole('button', { name: '指派' })).toBeDisabled()

    await user.type(instruction, '  复测 sqli 参数  ')
    await user.click(screen.getByRole('button', { name: '指派' }))
    expect(vi.mocked(assignTaskAction)).toHaveBeenCalledWith('t1', '复测 sqli 参数')
  })
})
