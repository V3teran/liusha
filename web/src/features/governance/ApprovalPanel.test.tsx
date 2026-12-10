import { describe, expect, it, vi, beforeEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { ApprovalItem } from '@/api/governance'
import { decideApproval } from '@/api/governance'
import { ConfirmHost } from '@/components/ui/confirm'
import { ApprovalPanel } from './ApprovalPanel'

// 只替换提交决定的接口；给决定人去前缀等纯函数（actorLabel）照常用真的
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
    reason: '比中 H1「删除类请求」：http_request 的 method 是 DELETE',
    call: { tool: 'http_request', arguments: { method: 'DELETE', url: 'http://target.local/item/7' } },
    operations: [{ tool: 'http_request', fields: { method: 'DELETE', url: 'http://target.local/item/7', body: '' } }],
    status: 'pending',
    note: '',
    created_at: '2026-12-05T08:00:00Z',
    task_goal: '测试本地靶机',
    task_active: true,
    task_source: 'direct',
    conversation_id: 'c-1',
    instruction: '验证删除接口的鉴权',
    ...over,
  }
}

function renderPanel(a: ApprovalItem, showTask = false) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <ApprovalPanel approval={a} showTask={showTask} />
        <ConfirmHost />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('ApprovalPanel', () => {
  beforeEach(() => mDecide.mockReset().mockResolvedValue(undefined))

  it('写明拦下了谁、比中的规则、原因与要做的操作，原始调用收在折叠里；任务入口指向对话', () => {
    renderPanel(item(), true)
    expect(screen.getByText('H1「删除类请求」')).toBeInTheDocument()
    expect(screen.getByText('拦下了执行者')).toBeInTheDocument()
    expect(screen.getByText('动作：验证删除接口的鉴权')).toBeInTheDocument()
    expect(screen.getByText('原因：比中 H1「删除类请求」：http_request 的 method 是 DELETE')).toBeInTheDocument()
    // 操作按参数逐行列出，空值的参数不占行
    expect(screen.getByText('要做的操作')).toBeInTheDocument()
    expect(screen.getByText('DELETE')).toBeInTheDocument()
    expect(screen.getByText('http://target.local/item/7')).toBeInTheDocument()
    expect(screen.queryByText('body')).toBeNull()
    expect(screen.getByText('原始调用：http_request')).toBeInTheDocument()
    expect(screen.getByText(/"method": "DELETE"/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: '测试本地靶机' })).toHaveAttribute('href', '/conversations/direct?conversation=c-1')
  })

  it('批准与驳回的说明：批准后系统先执行这一次调用、同样的操作不再问；驳回后不执行、评估者被驳回时记为无定论', async () => {
    const user = userEvent.setup()
    renderPanel(item())
    await user.click(screen.getByRole('button', { name: '批准' }))
    expect(screen.getByText(/系统执行这次调用，智能体接着做/)).toBeInTheDocument()
    await user.keyboard('{Escape}')
    await user.click(screen.getByRole('button', { name: '驳回' }))
    expect(screen.getByText(/这次调用不执行.*评估者被驳回时，这条发现记为无定论/)).toBeInTheDocument()
  })

  it('批准可以不写批注；驳回必须写理由', async () => {
    const user = userEvent.setup()
    renderPanel(item())
    await user.click(screen.getByRole('button', { name: '驳回' }))
    const reject = screen.getByRole('button', { name: '确认驳回' })
    expect(reject).toBeDisabled()
    await user.type(screen.getByRole('textbox'), '不允许改生产数据')
    await user.click(reject)
    await waitFor(() => expect(mDecide).toHaveBeenCalledWith('ap-1', 'reject', '不允许改生产数据'))

    await user.click(screen.getByRole('button', { name: '批准' }))
    await user.click(screen.getByRole('button', { name: '确认批准' }))
    await waitFor(() => expect(mDecide).toHaveBeenCalledWith('ap-1', 'approve', ''))
  })

  it('驳回写了一半的理由不串用：关掉弹层再点批准，批注是空的，也不能拿它顶替必填的驳回理由', async () => {
    const user = userEvent.setup()
    renderPanel(item())
    await user.click(screen.getByRole('button', { name: '驳回' }))
    await user.type(screen.getByRole('textbox'), '不允许改生产数据')
    await user.keyboard('{Escape}')
    await user.click(await screen.findByRole('button', { name: '丢弃修改' }))

    await user.click(screen.getByRole('button', { name: '批准' }))
    const approveNote = screen.getByRole('textbox')
    expect(approveNote).toHaveValue('')
    await user.click(screen.getByRole('button', { name: '确认批准' }))
    await waitFor(() => expect(mDecide).toHaveBeenCalledWith('ap-1', 'approve', ''))
  })

  it('决定的记录写明谁批准或驳回、何时、批注或理由（决定人不带 user: 前缀）；收回没有决定人，只写时刻', () => {
    const { rerender } = renderPanel(
      item({ status: 'rejected', note: '不允许改生产数据', decided_by: 'user:admin', decided_at: '2026-12-05T08:05:00Z' }),
    )
    expect(screen.getByText(/^admin 驳回于 .+：不允许改生产数据$/)).toBeInTheDocument()

    rerender(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <ApprovalPanel approval={item({ status: 'withdrawn', decided_at: '2026-12-05T08:06:00Z' })} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(screen.getByText(/^已收回 · .+$/)).toBeInTheDocument()
    expect(screen.getByText('已收回')).toBeInTheDocument()
  })

  it('已处理、已收回与任务已结束的审批不再给决定按钮', () => {
    const { rerender } = renderPanel(item({ status: 'approved', note: '只改这一条', decided_by: 'user:admin', decided_at: '2026-12-05T08:05:00Z' }))
    expect(screen.getByText('已批准')).toBeInTheDocument()
    expect(screen.getByText(/admin .*：只改这一条/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '批准' })).toBeNull()
    rerender(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <ApprovalPanel approval={item({ task_active: false })} />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    expect(screen.getByText('任务已结束')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '批准' })).toBeNull()
  })

  it('评估者被拦下：与执行者同一种写法，背景是它在验证的发现', () => {
    renderPanel(
      item({
        requested_by: 'evaluator',
        instruction: undefined,
        statement: '删除接口未鉴权',
        call: { tool: 'command_run', arguments: { command: 'mysql -e "DROP TABLE users"' } },
        operations: [{ tool: 'command_run', fields: { command: 'mysql -e "DROP TABLE users"' } }],
      }),
    )
    expect(screen.getByText('拦下了评估者')).toBeInTheDocument()
    expect(screen.getByText('验证：删除接口未鉴权')).toBeInTheDocument()
    expect(screen.queryByText(/^动作：/)).toBeNull()
    expect(screen.getByText('command')).toBeInTheDocument()
    expect(screen.getByText('mysql -e "DROP TABLE users"')).toBeInTheDocument()
    expect(screen.queryByText(/配方/)).toBeNull()
  })
})
