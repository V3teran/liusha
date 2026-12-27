import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ApprovalItem } from '@/api/governance'
import { decideApproval } from '@/api/governance'
import { ApiError } from '@/api/client'
import { BatchApprove } from './BatchApprove'

// 只替换决定接口；弹层里列出的内容与提交循环照常用真的
vi.mock('@/api/governance', async (importOriginal) => ({ ...(await importOriginal<typeof import('@/api/governance')>()), decideApproval: vi.fn() }))
const mDecide = decideApproval as unknown as ReturnType<typeof vi.fn>

function item(over: Partial<ApprovalItem> = {}): ApprovalItem {
  return {
    id: 'ap-1',
    task_id: 't-1',
    node_id: 'n-1',
    requested_by: 'executor',
    rule_code: 'H1',
    rule_name: '删除类请求',
    reason: '',
    operations: [{ tool: 'command_run', fields: { command: 'rm -rf /tmp/x', extra: '' } }],
    status: 'pending',
    note: '',
    created_at: '',
    task_goal: '清理靶机上的测试数据',
    task_active: true,
    task_source: 'direct',
    conversation_id: 'c-1',
    instruction: '删除临时目录',
    ...over,
  }
}

function renderBatch(approvals: ApprovalItem[]) {
  const props = { approvals, onDone: vi.fn() }
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <BatchApprove {...props} />
    </QueryClientProvider>,
  )
  return props
}

const openDialog = async (user: ReturnType<typeof userEvent.setup>) => {
  await user.click(screen.getByRole('button', { name: /批准所选/ }))
  return screen.getByRole('dialog', { name: /批准 \d+ 条审批/ })
}

describe('批准所选', () => {
  beforeEach(() => {
    mDecide.mockReset().mockResolvedValue(undefined)
  })

  it('没有选中任何审批时按钮禁用，不写数量', () => {
    renderBatch([])
    expect(screen.getByRole('button', { name: '批准所选' })).toBeDisabled()
  })

  it('按钮写明选中的条数', () => {
    renderBatch([item(), item({ id: 'ap-2' })])
    expect(screen.getByRole('button', { name: '批准所选（2）' })).toBeEnabled()
  })

  it('弹层逐条列出要批准的：规则、拦下了谁、任务与要做的操作（空参数不占行）', async () => {
    const user = userEvent.setup()
    renderBatch([item()])
    const dialog = await openDialog(user)
    expect(within(dialog).getByText('H1「删除类请求」')).toBeInTheDocument()
    expect(within(dialog).getByText('拦下了执行者')).toBeInTheDocument()
    expect(within(dialog).getByText('任务：清理靶机上的测试数据')).toBeInTheDocument()
    expect(within(dialog).getByText('动作：删除临时目录')).toBeInTheDocument()
    expect(within(dialog).getByText(/command_run（command：rm -rf \/tmp\/x）/)).toBeInTheDocument()
    expect(within(dialog).queryByText(/extra/)).toBeNull()
  })

  it('确认后逐条提交同一份批注，全部成功报出条数并收尾', async () => {
    const user = userEvent.setup()
    const { onDone } = renderBatch([item(), item({ id: 'ap-2', requested_by: 'evaluator', instruction: undefined, statement: '目录里还有测试文件' })])
    const dialog = await openDialog(user)
    await user.type(within(dialog).getByRole('textbox'), '只做这一次')
    await user.click(within(dialog).getByRole('button', { name: '确认批准' }))

    await waitFor(() => expect(mDecide).toHaveBeenCalledTimes(2))
    expect(mDecide).toHaveBeenCalledWith('ap-1', 'approve', '只做这一次', false)
    expect(mDecide).toHaveBeenCalledWith('ap-2', 'approve', '只做这一次', false)
    await waitFor(() => expect(onDone).toHaveBeenCalledTimes(1))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('批注可空：不写也能提交', async () => {
    const user = userEvent.setup()
    renderBatch([item()])
    const dialog = await openDialog(user)
    await user.click(within(dialog).getByRole('button', { name: '确认批准' }))
    await waitFor(() => expect(mDecide).toHaveBeenCalledWith('ap-1', 'approve', '', false))
  })

  it('部分失败：弹层不关、写明几条没批成与第一条的原因', async () => {
    const user = userEvent.setup()
    mDecide.mockRejectedValueOnce(new ApiError('POST', 409, '该审批已被处理'))
    mDecide.mockResolvedValueOnce(undefined)
    const { onDone } = renderBatch([item(), item({ id: 'ap-2' })])
    const dialog = await openDialog(user)
    await user.click(within(dialog).getByRole('button', { name: '确认批准' }))

    await waitFor(() => expect(screen.getByText(/1 条没能批准，其余已批准。原因：该审批已被处理/)).toBeInTheDocument())
    // 弹层开着让人看到原因：这一批没有收尾，也不能再点一次提交重复批准已成的那些
    expect(screen.getByRole('dialog', { name: /批准 \d+ 条审批/ })).toBeInTheDocument()
    expect(onDone).not.toHaveBeenCalled()
  })

  it('全部失败：一条都没批成，只说第一条的原因', async () => {
    const user = userEvent.setup()
    mDecide.mockRejectedValue(new ApiError('POST', 500, '服务忙'))
    renderBatch([item(), item({ id: 'ap-2' })])
    const dialog = await openDialog(user)
    await user.click(within(dialog).getByRole('button', { name: '确认批准' }))
    await waitFor(() => expect(screen.getByText('2 条都没能批准：服务忙')).toBeInTheDocument())
  })
})
