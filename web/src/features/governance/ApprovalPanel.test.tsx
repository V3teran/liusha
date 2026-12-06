import { describe, expect, it, vi, beforeEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import type { ApprovalItem } from '@/api/governance'
import { decideApproval } from '@/api/governance'
import { ApprovalPanel } from './ApprovalPanel'

// 只替换提交决定的接口；给决定人去前缀等纯函数（actorLabel）照常用真的
vi.mock('@/api/governance', async (importOriginal) => ({ ...(await importOriginal<typeof import('@/api/governance')>()), decideApproval: vi.fn() }))
const mDecide = decideApproval as unknown as ReturnType<typeof vi.fn>

function item(over: Partial<ApprovalItem> = {}): ApprovalItem {
  return {
    id: 'ap-1',
    task_id: 't-1',
    node_id: 'n-1',
    subject: 'action',
    requested_by: 'executor',
    rule_code: 'H1',
    rule_name: '改动数据',
    rule_condition: '改动目标数据之前',
    reason: '要改一条测试数据',
    call: { tool: 'http_request', arguments: { method: 'DELETE', url: 'http://target.local/item/7' } },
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
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('ApprovalPanel', () => {
  beforeEach(() => mDecide.mockReset().mockResolvedValue(undefined))

  it('执行前的申请展示规则、要执行的调用与理由，任务入口指向对话', () => {
    renderPanel(item(), true)
    expect(screen.getByText('H1「改动数据」')).toBeInTheDocument()
    expect(screen.getByText('要执行的调用：http_request')).toBeInTheDocument()
    expect(screen.getByText(/"method": "DELETE"/)).toBeInTheDocument()
    expect(screen.getByText('理由：要改一条测试数据')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: '测试本地靶机' })).toHaveAttribute('href', '/conversations/direct?conversation=c-1')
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

  it('假设的审批展示复现配方（复现会执行其中的操作）', () => {
    renderPanel(item({ subject: 'claim', call: undefined, statement: '删除接口未鉴权', recipe: { kind: 'steps' } }))
    expect(screen.getByText('复现配方（验证时按它执行其中的操作，可能不止一次）')).toBeInTheDocument()
    expect(screen.getByText('主张：删除接口未鉴权')).toBeInTheDocument()
    expect(screen.queryByText(/动作：/)).toBeNull()
    expect(screen.queryByText(/评估者复现前补上/)).toBeNull()
  })

  it('评估者复现前替假设补上的审批写明来历', () => {
    renderPanel(item({ subject: 'claim', requested_by: 'evaluator', call: undefined, statement: '删除接口未鉴权', recipe: {} }))
    expect(screen.getByText(/假设的复现配方 · 评估者复现前补上/)).toBeInTheDocument()
  })
})
