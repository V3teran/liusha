import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ApprovalsPage } from './ApprovalsPage'
import { decideApproval, listApprovals, type ApprovalItem } from '@/api/governance'
import { getTaskDetail } from '@/api/tasks'
import type { TaskSummary } from '@/api/types'

vi.mock('@/api/governance', () => ({
  listApprovals: vi.fn(),
  decideApproval: vi.fn(),
  countPendingApprovals: vi.fn(async () => 0),
}))
vi.mock('@/api/tasks', () => ({ getTaskDetail: vi.fn() }))

const mList = listApprovals as unknown as ReturnType<typeof vi.fn>
const mDecide = decideApproval as unknown as ReturnType<typeof vi.fn>
const mTask = getTaskDetail as unknown as ReturnType<typeof vi.fn>

const TASK = '11111111-1111-4111-8111-111111111111'

function item(over: Partial<ApprovalItem> = {}): ApprovalItem {
  return {
    id: 'ap-1',
    task_id: TASK,
    node_id: 'n-1',
    requested_by: 'executor',
    rule_code: 'H1',
    rule_name: '改动数据',
    reason: '比中 H1「改动数据」：http_request 的 method 是 POST',
    call: { tool: 'http_request', arguments: { method: 'POST', url: 'http://target.local/login' } },
    status: 'pending',
    note: '',
    created_at: '2026-12-05T08:00:00Z',
    task_goal: '测试本地靶机',
    task_active: true,
    task_source: 'direct',
    conversation_id: 'c-1',
    instruction: '验证登录接口',
    ...over,
  }
}

function LocationProbe() {
  return <output data-testid="location">{useLocation().search}</output>
}

function renderPage(path = '/approvals') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <ApprovalsPage />
        <LocationProbe />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const checkboxOf = (code: string) => screen.queryByRole('checkbox', { name: new RegExp(`^选中审批 ${code}：`) })

describe('ApprovalsPage（审批收件箱）', () => {
  beforeEach(() => {
    mList.mockReset()
    mDecide.mockReset().mockResolvedValue(undefined)
    mTask.mockReset()
  })

  it('页签叫「待批准」与「全部」：与任务列表、概览的「待批准 N」同一个说法', async () => {
    mList.mockResolvedValue({ approvals: [], total: 0 })
    renderPage()
    expect(await screen.findByRole('option', { name: '待批准' })).toBeTruthy()
    expect(screen.getByRole('option', { name: '全部' })).toBeTruthy()
    expect(await screen.findByText('暂无待批准的审批')).toBeTruthy()
    expect(screen.getByRole('region', { name: '审批列表' })).toHaveAttribute('tabindex', '0')
  })

  it('待批准页签：要人批准的审批可以勾选，勾了才能「批准所选」，同一条批注交给每一条', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValue({
      approvals: [
        item({ operations: [{ tool: 'http_request', fields: { method: 'POST', url: 'http://target.local/login' } }] }),
        item({ id: 'ap-2', rule_code: 'H2', rule_name: '删库', requested_by: 'evaluator', instruction: undefined, statement: '登录接口可注入' }),
        item({ id: 'ap-3', rule_code: 'H3', instruction: '没勾的这一条' }),
      ],
      total: 3,
    })
    renderPage()

    expect(await screen.findAllByRole('article')).toHaveLength(3)
    expect(screen.getByRole('button', { name: '批准所选' })).toBeDisabled()

    await user.click(checkboxOf('H1')!)
    await user.click(checkboxOf('H2')!)
    const batch = screen.getByRole('button', { name: '批准所选（2）' })
    await user.click(batch)

    // 弹层盖住了勾选的列表：逐条写明要批准的是什么，没勾的不在里面
    const list = screen.getByRole('list', { name: '要批准的审批' })
    const listed = within(list).getAllByRole('listitem')
    expect(listed).toHaveLength(2)
    expect(within(listed[0]).getByText('H1「改动数据」')).toBeTruthy()
    expect(within(listed[0]).getByText('任务：测试本地靶机')).toBeTruthy()
    expect(within(listed[0]).getByText('动作：验证登录接口')).toBeTruthy()
    expect(within(listed[0]).getByText('http_request（method：POST，url：http://target.local/login）')).toBeTruthy()
    expect(within(listed[1]).getByText('拦下了评估者')).toBeTruthy()
    expect(within(listed[1]).getByText('验证：登录接口可注入')).toBeTruthy()
    expect(within(list).queryByText('动作：没勾的这一条')).toBeNull()

    await user.type(screen.getByRole('textbox'), '只改测试数据')
    await user.click(screen.getByRole('button', { name: '确认批准' }))

    await waitFor(() => expect(mDecide).toHaveBeenCalledTimes(2))
    // 批量批准只是批准：不连动作一起否决（第四个参数为 false）
    expect(mDecide).toHaveBeenCalledWith('ap-1', 'approve', '只改测试数据', false)
    expect(mDecide).toHaveBeenCalledWith('ap-2', 'approve', '只改测试数据', false)
  })

  it('任务已结束的申请不要人处理：不给勾选，也不给决定按钮', async () => {
    mList.mockResolvedValue({ approvals: [item({ task_active: false })], total: 1 })
    renderPage()
    await screen.findAllByRole('article')
    expect(screen.getByText('任务已结束')).toBeTruthy()
    expect(checkboxOf('H1')).toBeNull()
    expect(screen.queryByRole('button', { name: '批准' })).toBeNull()
    expect(screen.queryByRole('button', { name: '批准所选' })).toBeNull()
  })

  it('「全部」页签里不给勾选：那里没有「批准所选」，勾了也没有去处', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValue({ approvals: [item(), item({ id: 'ap-2', status: 'approved' })], total: 2 })
    renderPage()
    await screen.findAllByRole('article')

    await user.selectOptions(screen.getByRole('combobox', { name: '审批状态' }), '全部')
    await waitFor(() => expect(mList).toHaveBeenLastCalledWith(expect.objectContaining({ status: 'all' })))
    await waitFor(() => expect(checkboxOf('H1')).toBeNull())
    expect(screen.queryByRole('button', { name: /批准所选/ })).toBeNull()
  })

  it('批准所选有一条没成：留下后端给的原因，不全说成「已被处理」', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValue({ approvals: [item(), item({ id: 'ap-2', rule_code: 'H2' })], total: 2 })
    mDecide.mockImplementation((id: string) =>
      id === 'ap-2' ? Promise.reject(new Error('数据库连接中断')) : Promise.resolve(undefined),
    )
    renderPage()
    await screen.findAllByRole('article')

    await user.click(checkboxOf('H1')!)
    await user.click(checkboxOf('H2')!)
    await user.click(screen.getByRole('button', { name: '批准所选（2）' }))
    await user.click(screen.getByRole('button', { name: '确认批准' }))

    expect(await screen.findByText('1 条没能批准，其余已批准。原因：数据库连接中断')).toBeTruthy()
  })

  it('待批准超过一页时能翻：分页条在待批准页签里也有', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValue({ approvals: [item()], total: 60 })
    renderPage()
    await screen.findAllByRole('article')
    expect(within(screen.getByRole('navigation', { name: '分页' })).getByText('60')).toBeTruthy()

    await user.click(screen.getByRole('button', { name: '下一页' }))
    await waitFor(() => expect(mList).toHaveBeenLastCalledWith(expect.objectContaining({ offset: 50 })))
  })

  it('从任务页的「待批准 N」进来（?task=）只看那个任务的审批，写明是哪个任务；清掉回到全部任务', async () => {
    const user = userEvent.setup()
    mTask.mockResolvedValue({ id: TASK, goal: '登录页越权排查' } as TaskSummary)
    mList.mockResolvedValue({ approvals: [item()], total: 1 })
    renderPage(`/approvals?task=${TASK}`)

    expect(await screen.findByText('任务：登录页越权排查')).toBeTruthy()
    expect(mList).toHaveBeenCalledWith({ status: 'pending', task: TASK, limit: 50, offset: 0 })

    await user.click(screen.getByRole('button', { name: /^清除范围/ }))
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent(''))
    await waitFor(() => expect(mList).toHaveBeenLastCalledWith(expect.objectContaining({ task: undefined })))
    await waitFor(() => expect(screen.queryByRole('button', { name: /^清除范围/ })).toBeNull())
  })

  it('限定了任务又切到「全部」：一次「清空筛选」把两样都清掉，回到全部任务的待批准', async () => {
    const user = userEvent.setup()
    mTask.mockRejectedValue(new Error('任务不存在'))
    mList.mockResolvedValue({ approvals: [], total: 0 })
    renderPage(`/approvals?task=${TASK}`)

    // 任务读不到时标签如实说读不到，不一直挂着「加载中」
    expect(await screen.findByText('任务：读取失败')).toBeTruthy()
    await user.selectOptions(screen.getByRole('combobox', { name: '审批状态' }), '全部')
    await waitFor(() => expect(mList).toHaveBeenLastCalledWith(expect.objectContaining({ status: 'all' })))

    await user.click(screen.getByRole('button', { name: '清空筛选' }))
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent(''))
    await waitFor(() => expect(mList).toHaveBeenLastCalledWith({ status: 'pending', task: undefined, limit: 50, offset: 0 }))
    expect(screen.queryByRole('button', { name: '清空筛选' })).toBeNull()
  })
})
