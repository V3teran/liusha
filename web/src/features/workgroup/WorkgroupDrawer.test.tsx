import { beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { Workgroup } from '@/api/workgroup'
import { listApprovals } from '@/api/governance'
import { useConversationStore } from '@/stores/conversation'
import type { TaskSituation } from './memberStatus'
import type { WorkgroupPanel } from './useWorkgroup'
import { AnnouncementBar, WorkgroupButtons, WorkgroupDrawer } from './WorkgroupDrawer'

// 公告面板是独立的一块（有自己的测试面），这里只认抽屉把它装了进来
vi.mock('./AnnouncementPanel', () => ({ AnnouncementPanel: (props: { id: string }) => <div data-testid="announcement-panel" data-id={props.id} /> }))
vi.mock('@/api/governance', async (importOriginal) => ({ ...(await importOriginal<typeof import('@/api/governance')>()), listApprovals: vi.fn() }))
const mListApprovals = listApprovals as unknown as ReturnType<typeof vi.fn>

const members = [
  { code: 'planner', name: '规划者', description: '负责规划' },
  { code: 'executor', name: '执行者', description: '负责执行' },
  { code: 'evaluator', name: '评估者', description: '负责验证' },
  { code: 'monitor', name: '监察者', description: '负责复核' },
] as Workgroup['members']

const group = (over: Partial<Workgroup> = {}): Workgroup =>
  ({
    owner: 'admin',
    owner_duty: '群主下发任务、批准审批。',
    can_manage: true,
    members,
    announcement: null,
    version: 0,
    ...over,
  }) as Workgroup

function renderDrawer(over: Record<string, unknown> = {}) {
  const props = {
    id: 'c-1',
    panel: 'members' as WorkgroupPanel,
    hasTask: true,
    group: group(),
    error: null as unknown,
    onRetry: vi.fn(),
    onClose: vi.fn(),
    agents: [] as string[],
    onAgentsChange: vi.fn(),
    task: 'running' as TaskSituation,
    taskId: 't-1' as string | undefined,
    ...over,
  }
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={qc}><WorkgroupDrawer {...props} /></QueryClientProvider>)
  return props
}

const statusRowOf = (name: string) => within(screen.getByText(name).closest('li') as HTMLElement)

describe('WorkgroupDrawer 群成员抽屉', () => {
  beforeEach(() => {
    mListApprovals.mockReset().mockResolvedValue({ approvals: [], total: 0 })
    useConversationStore.setState({ messages: [], seqSet: new Set(), withdrawn: new Set(), lastSeq: 0, liveStreams: {}, liveOrder: [], awaitingReply: false })
  })

  it('名册是助手加四个工作成员；普通会话没有群主行，只有你与助手', () => {
    renderDrawer()
    expect(screen.getByRole('dialog', { name: '群成员' })).toBeInTheDocument()
    for (const name of ['助手', '规划者', '执行者', '评估者', '监察者']) {
      expect(screen.getByText(name)).toBeInTheDocument()
    }
    expect(screen.getByText('你（admin）')).toBeInTheDocument()
    cleanup()

    renderDrawer({ hasTask: false, group: undefined, taskId: undefined, task: 'unknown' })
    expect(screen.getByRole('dialog', { name: '会话成员' })).toBeInTheDocument()
    expect(screen.getByText('你')).toBeInTheDocument()
    expect(screen.queryByText('规划者')).toBeNull()
  })

  it('每个状态都有可核实的依据：助手在回答中、在途工作的成员工作中、等审批的等待审批、其余待命', async () => {
    mListApprovals.mockResolvedValue({ approvals: [{ requested_by: 'evaluator' }], total: 1 })
    useConversationStore.setState({ awaitingReply: true, liveOrder: ['executor:r1'] })
    renderDrawer()
    await waitFor(() => expect(screen.getByText('等待审批')).toBeInTheDocument())
    expect(statusRowOf('助手').getByText('回答中')).toBeInTheDocument()
    expect(statusRowOf('执行者').getByText('工作中')).toBeInTheDocument()
    expect(statusRowOf('评估者').getByText('等待审批')).toBeInTheDocument()
    expect(statusRowOf('规划者').getByText('待命')).toBeInTheDocument()
  })

  it('任务暂停与结束对全体工作成员成立', async () => {
    renderDrawer({ task: 'paused' })
    await waitFor(() => expect(screen.getAllByText('已暂停')).toHaveLength(4))
    // 助手不受任务暂停影响
    expect(statusRowOf('助手').getByText('待命')).toBeInTheDocument()
    cleanup()

    renderDrawer({ task: 'ended' })
    await waitFor(() => expect(screen.getAllByText('已结束')).toHaveLength(4))
  })

  it('读不到任务处境时如实写状态未知，不猜', () => {
    renderDrawer({ task: 'unknown' })
    expect(screen.getAllByText('状态未知')).toHaveLength(4)
  })

  it('群主行写职责；群里还没有群主时写群主待确认', () => {
    renderDrawer()
    expect(screen.getByText('群主')).toBeInTheDocument()
    expect(screen.getByText('群主下发任务、批准审批。')).toBeInTheDocument()

    renderDrawer({ group: group({ owner: null }) })
    expect(screen.getByText('群主待确认')).toBeInTheDocument()
  })

  it('提及把成员代码记下来并关闭抽屉；只看发言单选切换，再点回到全部', async () => {
    const user = userEvent.setup()
    const props = renderDrawer()
    await user.click(statusRowOf('执行者').getByRole('button', { name: '提及执行者' }))
    expect(props.onClose).toHaveBeenCalledTimes(1)

    await user.click(statusRowOf('执行者').getByRole('button', { name: '只看执行者发言' }))
    expect(props.onAgentsChange).toHaveBeenCalledWith(['executor'])
    cleanup()

    const filtered = renderDrawer({ agents: ['executor'] })
    const toggle = screen.getByRole('button', { name: '查看全部发言' })
    expect(toggle.getAttribute('aria-pressed')).toBe('true')
    await user.click(toggle)
    expect(filtered.onAgentsChange).toHaveBeenCalledWith([])
  })

  it('工作群加载失败给重试；刷新失败时成员名单仍在，失败条浮在上方', async () => {
    const user = userEvent.setup()
    const fresh = renderDrawer({ group: undefined, error: new Error('boom') })
    expect(screen.getByText('工作群加载失败')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '重试' }))
    expect(fresh.onRetry).toHaveBeenCalledTimes(1)
    cleanup()

    renderDrawer({ error: new Error('boom') })
    expect(screen.getByText('工作群刷新失败')).toBeInTheDocument()
    expect(screen.getByText('规划者')).toBeInTheDocument()
  })

  it('公告面板模式：标题换成群公告，装进来的是公告面板', () => {
    renderDrawer({ panel: 'announcement' })
    expect(screen.getByRole('dialog', { name: '群公告' })).toBeInTheDocument()
    expect(screen.getByTestId('announcement-panel').getAttribute('data-id')).toBe('c-1')
    expect(screen.queryByText('规划者')).toBeNull()
  })
})

describe('WorkgroupButtons 群入口按钮', () => {
  it('有任务：写群成员与人数（群主、助手加工作成员），旁边有群公告；点击分别打开', async () => {
    const user = userEvent.setup()
    const onOpen = vi.fn()
    render(<WorkgroupButtons hasTask group={group()} onOpen={onOpen} />)
    await user.click(screen.getByRole('button', { name: /群成员 6/ }))
    expect(onOpen).toHaveBeenCalledWith('members')
    await user.click(screen.getByRole('button', { name: '群公告' }))
    expect(onOpen).toHaveBeenCalledWith('announcement')
  })

  it('还没有取到工作群时人数不猜；普通会话写会话成员（你与助手），没有群公告', () => {
    const onOpen = vi.fn()
    const { rerender } = render(<WorkgroupButtons hasTask group={undefined} onOpen={onOpen} />)
    expect(screen.getByRole('button', { name: /群成员/ }).textContent).toBe('群成员')

    rerender(<WorkgroupButtons hasTask={false} group={undefined} onOpen={onOpen} />)
    expect(screen.getByRole('button', { name: /会话成员/ }).textContent).toBe('会话成员 2')
    expect(screen.queryByRole('button', { name: '群公告' })).toBeNull()
  })
})

describe('AnnouncementBar 公告条', () => {
  const barGroup = (announcement: Workgroup['announcement']) => group({ announcement })

  it('没有公告或已删除时不占位', () => {
    const onOpen = vi.fn()
    const { rerender } = render(<AnnouncementBar group={barGroup(null)} onOpen={onOpen} />)
    expect(screen.queryByRole('button', { name: '展开群公告' })).toBeNull()
    rerender(<AnnouncementBar group={barGroup({ version: 2, content: '', actor: '', created_at: '', deleted: true })} onOpen={onOpen} />)
    expect(screen.queryByRole('button', { name: '展开群公告' })).toBeNull()
  })

  it('露第一条，多条时写明共几条；点击展开公告面板', async () => {
    const user = userEvent.setup()
    const onOpen = vi.fn()
    render(<AnnouncementBar group={barGroup({ version: 1, content: '先取证再利用\n不要动业务数据', actor: '', created_at: '', deleted: false })} onOpen={onOpen} />)
    expect(screen.getByRole('button', { name: '展开群公告' }).textContent).toContain('先取证再利用')
    const bar = screen.getByRole('button', { name: '展开群公告' })
    expect(bar.textContent).toContain('等 2 条')
    expect(bar).toHaveAccessibleDescription(/等 2 条/)
    await user.click(screen.getByRole('button', { name: '展开群公告' }))
    expect(onOpen).toHaveBeenCalledWith('announcement')
  })
})
