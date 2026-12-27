import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { rejectTaskAction } from '@/api/tasks'
import type { GraphNode } from '@/api/explorationgraph'
import { RejectActionDialog } from './RejectActionDialog'

vi.mock('@/api/tasks', () => ({ rejectTaskAction: vi.fn() }))

const action = (over: Partial<GraphNode> = {}): GraphNode =>
  ({ id: 'a12', task_id: 't1', kind: 'action', instruction: '爆破登录口令', state: 'open', ...over }) as unknown as GraphNode

const renderDialog = (onOpenChange = vi.fn(), node = action()) => {
  const ret = render(
    <RejectActionDialog action={node} onOpenChange={onOpenChange} />,
    { wrapper: ({ children }) => <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider> },
  )
  return { onOpenChange, ...ret }
}

describe('RejectActionDialog 否决动作', () => {
  beforeEach(() => {
    vi.mocked(rejectTaskAction).mockReset()
    vi.mocked(rejectTaskAction).mockResolvedValue(undefined as never)
  })

  it('危险操作：不写原因不能提交', async () => {
    const user = userEvent.setup()
    renderDialog()
    expect(screen.getByRole('button', { name: '确认否决' })).toBeDisabled()
    await user.type(screen.getByLabelText('否决原因'), '   ')
    expect(screen.getByRole('button', { name: '确认否决' })).toBeDisabled()
  })

  it('执行中的动作说明会立即中断；未开始的说明不会再执行', () => {
    const first = renderDialog(vi.fn(), action({ state: 'running' }))
    expect(screen.getByText(/执行中的动作会立即中断，已产出的观察保留/)).toBeInTheDocument()
    first.unmount()
    renderDialog(vi.fn(), action({ state: 'open' }))
    expect(screen.getByText(/这一步不会再执行/)).toBeInTheDocument()
  })

  it('提交交回任务、动作与去掉首尾空白的原因；成功后收起弹层', async () => {
    const user = userEvent.setup()
    const { onOpenChange } = renderDialog(vi.fn(), action({ state: 'running' }))
    await user.type(screen.getByLabelText('否决原因'), '  与已完成的工作重复  ')
    await user.click(screen.getByRole('button', { name: '确认否决' }))
    expect(vi.mocked(rejectTaskAction)).toHaveBeenCalledWith('t1', 'a12', '与已完成的工作重复')
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false))
  })
})
