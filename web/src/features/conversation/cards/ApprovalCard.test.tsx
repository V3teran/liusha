import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { Message } from '@/api/types'

vi.mock('@/features/governance/useGovernanceQueries', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/features/governance/useGovernanceQueries')>()),
  useApproval: vi.fn(),
}))
vi.mock('@/features/governance/ApprovalPanel', () => ({
  ApprovalPanel: ({ approval }: { approval: { id: string } }) => <div data-testid="panel">面板：{approval.id}</div>,
}))

import { ApprovalCard } from './ApprovalCard'
import { useApproval } from '@/features/governance/useGovernanceQueries'

const msg = (): Message =>
  ({ seq: 5, role: 'assistant', kind: 'event', conversation_id: 'c', created_at: '', content: '', metadata: { kind: 'approval', approval_id: 'ap-9' } }) as Message

const ret = (over: Record<string, unknown> = {}) =>
  ({ isLoading: false, error: null, data: { id: 'ap-9' }, refetch: vi.fn(), ...over }) as never

describe('ApprovalCard 时间线上的审批卡', () => {
  beforeEach(() => {
    vi.mocked(useApproval).mockReset()
    vi.mocked(useApproval).mockReturnValue(ret())
  })

  it('按消息上的审批 ID 现取状态，交给 ApprovalPanel 呈现', () => {
    render(<ApprovalCard msg={msg()} />)
    expect(vi.mocked(useApproval)).toHaveBeenCalledWith('ap-9')
    expect(screen.getByTestId('panel')).toHaveTextContent('面板：ap-9')
    expect(screen.getByText('审批')).toBeInTheDocument()
  })

  it('还在取时显示加载中', () => {
    vi.mocked(useApproval).mockReturnValue(ret({ isLoading: true, data: undefined }))
    render(<ApprovalCard msg={msg()} />)
    expect(screen.queryByTestId('panel')).not.toBeInTheDocument()
  })

  it('审批已删除（404）如实写一行，不当作故障给重试', () => {
    vi.mocked(useApproval).mockReturnValue(ret({ data: undefined, error: new ApiError('GET', 404) }))
    render(<ApprovalCard msg={msg()} />)
    expect(screen.getByText('这条审批已不存在')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /重试/ })).not.toBeInTheDocument()
  })

  it('读取失败给出错误态与重试', async () => {
    const user = userEvent.setup()
    const refetch = vi.fn()
    vi.mocked(useApproval).mockReturnValue(ret({ data: undefined, error: new Error('超时'), refetch }))
    render(<ApprovalCard msg={msg()} />)
    await user.click(screen.getByRole('button', { name: /重试/ }))
    expect(refetch).toHaveBeenCalledOnce()
  })
})
