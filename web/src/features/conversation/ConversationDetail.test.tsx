import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render as rtlRender, screen, waitFor, within } from '@testing-library/react'
import type { ComponentProps, ReactElement } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ConversationDetail } from './ConversationDetail'
import { conversationKeys } from './useConversationQueries'
import { useConversationStore } from '@/stores/conversation'
import * as apiClient from '@/api/conversations'
import { getWorkgroup } from '@/api/workgroup'
import * as tasksClient from '@/api/tasks'
import * as sseHook from '@/features/conversation/eventStream'
import { ApiError } from '@/api/client'
import userEvent from '@testing-library/user-event'
import type { Conversation, Message, TaskSummary, TaskUsage } from '@/api/types'

vi.mock('@/api/conversations', () => ({
  listMessages: vi.fn(),
  postDiscussion: vi.fn(),
  getConversation: vi.fn(),
  startConversation: vi.fn(),
  followUp: vi.fn(),
  listAssistantModels: vi.fn(),
  setAssistantModel: vi.fn(),
}))

vi.mock('@/api/workgroup', () => ({ getWorkgroup: vi.fn() }))

vi.mock('@/api/tasks', () => ({
  controlTask: vi.fn(),
  getTaskDetail: vi.fn(),
  getTaskRun: vi.fn(),
  getTaskUsage: vi.fn(),
}))

vi.mock('@/features/conversation/eventStream', () => ({
  openConversationStream: vi.fn(() => ({ close: vi.fn() })),
}))

// 按智能体筛选的取舍由页面经属性交给详情：这些用例不关心它，统一给缺省（不筛）。
function Detail(props: Omit<ComponentProps<typeof ConversationDetail>, 'agents' | 'onAgentsChange'>) {
  return <ConversationDetail {...props} agents={[]} onAgentsChange={vi.fn()} />
}

// 每个用例一个独立的 QueryClient：缓存不跨用例。rerender 沿用同一个 client。
function render(ui: ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const wrap = (el: ReactElement) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>{el}</MemoryRouter>
    </QueryClientProvider>
  )
  const r = rtlRender(wrap(ui))
  return { ...r, client, rerender: (el: ReactElement) => r.rerender(wrap(el)) }
}

/** 等对话本身加载完：后面「没有去取任务」的断言才算数（加载完才知道它没有关联任务）。 */
function settledConversation(client: QueryClient) {
  return waitFor(() => expect(client.getQueryState(conversationKeys.detail('c1'))?.status).toBe('success'))
}

const conv = (over: Partial<Conversation> = {}): Conversation =>
  ({ id: 'c1', title: '测试', task_id: 'o1', created_at: '', updated_at: '', ...over }) as Conversation

const taskOf = (over: Partial<TaskSummary> = {}): TaskSummary =>
  ({ id: 'o1', status: 'completed', paused: false, ...over }) as TaskSummary

const usageOf = (over: Partial<TaskUsage> = {}): TaskUsage => ({
  tokens: { in: 0, out: 0, cached: 0 },
  llm_calls: 0,
  llm_latency_ms: 0,
  tool_calls: 0,
  tool_duration_ms: 0,
  elapsed_ms: 0,
  by_role: [],
  ...over,
})

function withTask(over: Partial<TaskSummary>) {
  vi.mocked(tasksClient.getTaskDetail).mockResolvedValue(taskOf(over))
}

// 假定时器下数据一环扣一环地到位（对话 → 任务 → 用量）：分几小步推进，每步之间让出事件循环。
// 一共推进 100ms，够数据到位，又不到走秒的一拍。
const settleUnderFakeTimers = async () => {
  for (let i = 0; i < 10; i++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10)
    })
  }
}

describe('ConversationDetail', () => {
  beforeEach(() => {
    useConversationStore.getState().reset()
    vi.mocked(getWorkgroup).mockResolvedValue({ owner: null, owner_duty: '发起工作、参与交流、管理群公告、作出正式决定', can_manage: false, members: [], version: 0, announcement: null })
    vi.mocked(apiClient.listMessages).mockResolvedValue([])
    vi.mocked(apiClient.getConversation).mockResolvedValue(conv())
    // 这些用例不关心给助手选模型：按「一个能用的都没有」回，输入框底部就不出现那两个下拉
    vi.mocked(apiClient.listAssistantModels).mockResolvedValue({ models: [], defaults: [] })
    vi.mocked(tasksClient.getTaskRun).mockResolvedValue(null)
    vi.mocked(tasksClient.getTaskDetail).mockResolvedValue(taskOf())
    vi.mocked(tasksClient.getTaskUsage).mockResolvedValue(usageOf())
  })
  afterEach(() => {
    vi.clearAllMocks()
  })

  it('普通会话只有你和助手，不请求工作群，也没有公告', async () => {
    vi.mocked(apiClient.getConversation).mockResolvedValue(conv({ task_id: '' }))
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: /会话成员/ }))
    expect(screen.getByText('你')).toBeTruthy()
    expect(screen.getByText('助手')).toBeTruthy()
    expect(screen.queryByText('群公告')).toBeNull()
    expect(getWorkgroup).not.toHaveBeenCalled()
  })

  it('工作卡片回复进入同一会话的公开讨论，可撤销后重发并保留原消息序号', async () => {
    const user = userEvent.setup()
    const original = { seq: 8, conversation_id: 'c1', role: 'assistant', kind: 'message', content: '这里是汇总', created_at: '', metadata: null } as Message
    vi.mocked(apiClient.listMessages).mockResolvedValue([original])
    vi.mocked(apiClient.postDiscussion).mockResolvedValue({ ...original, seq: 9, role: 'user', kind: 'event', content: '回复内容', metadata: {kind: 'discussion', reply_to: 8, actor: 'alice'} } as Message)
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    await user.click(await screen.findByRole('button', {name: '回复'}))
    expect(screen.getByLabelText('消息用途')).toHaveValue('discussion')
    expect(screen.getByText('回复：这里是汇总')).toBeTruthy()
    const box = screen.getByLabelText('消息输入')
    await user.type(box, '回复内容{Enter}')
    await user.click(screen.getByText('撤销发送'))
    expect(apiClient.postDiscussion).not.toHaveBeenCalled()
    expect(box).toHaveValue('回复内容')
    await user.click(screen.getByRole('button', {name:'发送'}))
    await user.click(screen.getByText('立即发送'))
    expect(apiClient.postDiscussion).toHaveBeenCalledWith('c1', '回复内容', [], 8, [])
    expect(apiClient.followUp).not.toHaveBeenCalled()
    expect(await screen.findByRole('button', {name:/跳到原消息/})).toBeTruthy()
  })

  it('成员使用真实账号和服务端简介；提及只通知当前输入框', async () => {
    const mention = vi.fn()
    window.addEventListener('workgroup:mention', mention)
    try {
      vi.mocked(getWorkgroup).mockResolvedValue({
        owner: 'alice', owner_duty: '发起工作、参与交流、管理群公告、作出正式决定', can_manage: false, announcement: null, version: 0,
        members: [{ code: 'planner', name: '小林', description: '负责计划' }],
      })
      render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
      await userEvent.click(await screen.findByRole('button', { name: /群成员/ }))
      expect(await screen.findByText('alice')).toBeTruthy()
      // 群主也有职责一行，与服务端给助手看的名册同一句
      expect(screen.getByText('发起工作、参与交流、管理群公告、作出正式决定')).toBeTruthy()
      expect(screen.getByText('负责计划')).toBeTruthy()
      await userEvent.click(screen.getByRole('button', { name: '提及小林' }))
      await waitFor(() => expect(mention).toHaveBeenCalledWith(expect.objectContaining({ detail: { code: 'planner', conversationId: 'c1' } })))
    } finally {
      window.removeEventListener('workgroup:mention', mention)
    }
  })

  it('群主待确认时不冒充当前账号；一批消息中间的公告事件也会刷新置顶', async () => {
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: /群成员/ }))
    expect(await screen.findByText('群主待确认')).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: '关闭' }))
    expect(screen.queryByLabelText('展开群公告')).toBeNull()
    vi.mocked(getWorkgroup).mockResolvedValue({ owner: null, owner_duty: '发起工作、参与交流、管理群公告、作出正式决定', can_manage: false, members: [], version: 1,
      announcement: { version: 1, content: '会议改到周二', created_at: '2026-01-02T00:00:00Z', actor: 'alice', deleted: false },
    })
    act(() => {
      const { ingest } = useConversationStore.getState()
      ingest({ conversation_id: 'c1', seq: 1, kind: 'event', metadata: { kind: 'announcement', version: 1 }, content: '' } as Message)
      ingest({ conversation_id: 'c1', seq: 2, kind: 'message', role: 'user', metadata: null, content: '收到', created_at: '2026-01-02T00:00:00Z' })
    })
    await userEvent.click(await screen.findByLabelText('展开群公告'))
    expect(await screen.findByText('第 1 版')).toBeTruthy()
    expect(screen.queryByText('修改公告')).toBeNull()
    expect(screen.queryByText('删除公告')).toBeNull()
  })

  // 公告是分条的：置顶的那一行只露第一条、写明一共几条；全文在抽屉里按条排开。
  it('置顶的公告露第一条并写明共几条，全文在抽屉里按条排开', async () => {
    vi.mocked(getWorkgroup).mockResolvedValue({ owner: 'alice', owner_duty: '发起工作、参与交流、管理群公告、作出正式决定', can_manage: false, members: [], version: 2,
      announcement: { version: 2, content: '所有公开报告使用中文。\n不确定的内容明确标注。', created_at: '2026-01-02T00:00:00Z', actor: 'alice', deleted: false },
    })
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    const bar = await screen.findByLabelText('展开群公告')
    expect(bar).toHaveTextContent('所有公开报告使用中文。')
    expect(bar).toHaveTextContent('等 2 条')
    expect(bar).not.toHaveTextContent('不确定的内容明确标注')
    await userEvent.click(bar)
    const items = await screen.findByRole('list', { name: '公告分条' })
    expect(within(items).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['所有公开报告使用中文。', '不确定的内容明确标注。'])
  })

  it('无 convId（人工下发 direct）显示空状态引导文案', async () => {
    render(<Detail source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    expect(await screen.findByText('开始新会话')).toBeTruthy()
  })

  it('无 convId（代理捕获 proxy）显示「未选择代理批次」', async () => {
    render(<Detail source="proxy" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    expect(await screen.findByText('未选择代理批次')).toBeTruthy()
  })

  it('打开着的对话在别处被删掉：刷新时回 404，关掉实时流、显示「会话不存在」', async () => {
    vi.useFakeTimers()
    try {
      const close = vi.fn()
      vi.mocked(sseHook.openConversationStream).mockReturnValue({ close } as never)
      vi.mocked(apiClient.listMessages).mockResolvedValue([
        { seq: 1, conversation_id: 'c1', role: 'user', kind: 'message', content: 'hi', metadata: null, created_at: '' },
      ])
      render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
      await settleUnderFakeTimers()
      expect(screen.queryByText('会话不存在')).toBeNull()
      // 有消息落定，防抖刷新已排上；刷新之前对话被删掉了
      vi.mocked(apiClient.getConversation).mockRejectedValue(new ApiError('GET', 404, '会话不存在'))
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1000)
      })
      await settleUnderFakeTimers()
      expect(screen.getByText('会话不存在')).toBeTruthy()
      expect(close).toHaveBeenCalled()
    } finally {
      vi.useRealTimers()
    }
  })

  it('有 convId 时拉取历史消息并订阅 SSE', async () => {
    vi.mocked(apiClient.listMessages).mockResolvedValue([
      { seq: 1, conversation_id: 'c1', role: 'user', kind: 'message', content: 'hi', metadata: null, created_at: '' },
    ])
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    await waitFor(() => expect(apiClient.listMessages).toHaveBeenCalledWith('c1'))
    expect(sseHook.openConversationStream).toHaveBeenCalled()
  })

  it('历史请求返回前组件已卸载：不得再建立 SSE 连接', async () => {
    let resolve!: (v: never[]) => void
    vi.mocked(apiClient.listMessages).mockReturnValue(new Promise((r) => (resolve = r)))
    const { unmount } = render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    await waitFor(() => expect(apiClient.listMessages).toHaveBeenCalledWith('c1'))
    unmount()
    resolve([])
    await new Promise((r) => setTimeout(r, 0))
    expect(sseHook.openConversationStream).not.toHaveBeenCalled()
  })

  it('历史加载失败显示错误重试卡', async () => {
    vi.mocked(apiClient.listMessages).mockRejectedValue(new Error('network'))
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    expect(await screen.findByText('加载会话失败')).toBeTruthy()
    expect(screen.getByText('重试')).toBeTruthy()
  })

  it('点击重试重新加载历史', async () => {
    vi.mocked(apiClient.listMessages).mockRejectedValueOnce(new Error('network'))
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    const retryBtn = await screen.findByText('重试')
    vi.mocked(apiClient.listMessages).mockResolvedValueOnce([])
    retryBtn.click()
    await waitFor(() => expect(apiClient.listMessages).toHaveBeenCalledTimes(2))
  })

  it('只在当前轮排队时提示一句；开始运行由时间线的「任务已开始」交代，顶栏下不重复', async () => {
    withTask({ status: 'active' })
    const run = { id: 'one', status: 'pending', created_at: '', process: '', heartbeat_at: null }
    vi.mocked(tasksClient.getTaskRun).mockResolvedValue(run)
    const { client } = render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    expect(await screen.findByText('本轮已排队，尚未开始')).toBeTruthy()
    vi.mocked(tasksClient.getTaskRun).mockResolvedValue({ ...run, status: 'running' })
    await act(() => client.invalidateQueries({ queryKey: ['tasks', 'run', 'o1'] }))
    await waitFor(() => expect(screen.queryByText('本轮已排队，尚未开始')).toBeNull())
    expect(screen.queryByText('本轮已开始运行')).toBeNull()
  })

  it('从话题内回复时带回原消息，使用同一个公开讨论输入框', async () => {
    const user = userEvent.setup()
    const m: Message = { seq: 1, kind: 'message', content: '本期汇总', role: 'user', conversation_id: 'c1', created_at: '', metadata: null }
    vi.mocked(apiClient.listMessages).mockResolvedValue([m, { ...m, seq: 2, kind: 'event', content: '讨论二',
      metadata: { kind: 'discussion', reply_to: 1, actor: 'alice' } as Message['metadata'] }])
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    const open = await screen.findAllByRole('button', { name: '查看话题 · 1 条回复' })
    await user.click(open[0])
    await user.click(screen.getAllByRole('button', { name: '回复这条' })[1])
    expect(await screen.findByText('回复：讨论二')).toBeTruthy()
    expect(screen.getByLabelText('消息用途')).toHaveValue('discussion')
    expect(screen.getByLabelText('消息输入')).toHaveFocus()
  })

  // 任务状态只在会话列表的那一行（状态徽章）：顶栏不再写一遍，运行中、暂停中、已结束都一样。
  it('扫描运行中显示 暂停/停止 控制组，顶栏不放状态文字', async () => {
    withTask({ status: 'active' })
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    expect(await screen.findByRole('button', { name: '暂停任务' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '停止任务' })).toBeTruthy()
    expect(screen.queryByText('智能体工作中…')).toBeNull()
  })

  it('暂停中显示 继续/停止 控制组，顶栏不放状态文字', async () => {
    withTask({ status: 'active', paused: true })
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    expect(await screen.findByRole('button', { name: '继续任务' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '停止任务' })).toBeTruthy()
    expect(screen.queryByText('已暂停（进度保留）')).toBeNull()
    expect(screen.queryByText('智能体工作中…')).toBeNull()
  })

  it('已结束的任务顶栏同样不放状态文字', async () => {
    withTask({ status: 'aborted' })
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    await waitFor(() => expect(tasksClient.getTaskDetail).toHaveBeenCalledWith('o1'))
    expect(screen.queryByText('已中止')).toBeNull()
    expect(screen.queryByText('已完成')).toBeNull()
  })

  it('点击暂停任务直接调用任务控制端点（可逆，无确认弹层）', async () => {
    withTask({ status: 'active' })
    vi.mocked(tasksClient.controlTask).mockResolvedValue(undefined)
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    ;(await screen.findByRole('button', { name: '暂停任务' })).click()
    await waitFor(() => expect(tasksClient.controlTask).toHaveBeenCalledWith('o1', 'pause'))
  })

  it('暂停中点切换钮直接调用任务控制端点（resume）', async () => {
    withTask({ status: 'active', paused: true })
    vi.mocked(tasksClient.controlTask).mockResolvedValue(undefined)
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    ;(await screen.findByRole('button', { name: '继续任务' })).click()
    await waitFor(() => expect(tasksClient.controlTask).toHaveBeenCalledWith('o1', 'resume'))
  })

  it('点击停止任务经确认弹层后调用任务控制端点（stop）', async () => {
    withTask({ status: 'active' })
    vi.mocked(tasksClient.controlTask).mockResolvedValue(undefined)
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    ;(await screen.findByRole('button', { name: '停止任务' })).click()
    expect(tasksClient.controlTask).not.toHaveBeenCalled()
    ;(await screen.findByRole('button', { name: '确认停止' })).click()
    await waitFor(() => expect(tasksClient.controlTask).toHaveBeenCalledWith('o1', 'stop'))
  })

  it('停止任务在确认弹层取消时不调用端点', async () => {
    withTask({ status: 'active' })
    vi.mocked(tasksClient.controlTask).mockResolvedValue(undefined)
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    ;(await screen.findByRole('button', { name: '停止任务' })).click()
    ;(await screen.findByRole('button', { name: '取消' })).click()
    await waitFor(() => expect(screen.queryByRole('button', { name: '确认停止' })).toBeNull())
    expect(tasksClient.controlTask).not.toHaveBeenCalled()
  })

  it('运行态翻转触发 onRunningChanged 回调（新消息落定后按任务刷新状态）', async () => {
    const onRunningChanged = vi.fn()
    withTask({ status: 'completed' })
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={onRunningChanged} />)
    await waitFor(() => expect(tasksClient.getTaskDetail).toHaveBeenCalledWith('o1'))
    onRunningChanged.mockClear()

    withTask({ status: 'active' })
    act(() => useConversationStore.getState().ingest({ seq: 9, conversation_id: 'c1', role: 'assistant', kind: 'event', content: '', metadata: null, created_at: '' }))
    expect(await screen.findByRole('button', { name: '暂停任务' }, { timeout: 3000 })).toBeTruthy()
    expect(onRunningChanged).toHaveBeenCalled()
  })

  // 去处（任务、发现、探索图、模型调用）都在会话列表行的「⋯」菜单里，顶栏一个都不放
  it('顶栏不放去处', async () => {
    withTask({ status: 'completed', conversation_id: 'c1', finding_count: 2, source: 'direct' })
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    await waitFor(() => expect(tasksClient.getTaskDetail).toHaveBeenCalledWith('o1'))
    for (const name of ['任务', '发现', '探索图', '模型调用']) {
      expect(screen.queryByRole('link', { name })).toBeNull()
    }
  })

  it('普通会话（没有任务）不显示控制组，也不取任务', async () => {
    vi.mocked(apiClient.getConversation).mockResolvedValue(conv({ task_id: '' }))
    const { client } = render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    await settledConversation(client)
    expect(screen.queryByRole('button', { name: '停止任务' })).toBeNull()
    expect(screen.queryByRole('link', { name: '任务' })).toBeNull()
    expect(tasksClient.getTaskDetail).not.toHaveBeenCalled()
    expect(tasksClient.getTaskUsage).not.toHaveBeenCalled()
  })

  it('普通会话转为执行后（对话关联上任务），新消息落定即接上任务状态与控制组', async () => {
    vi.mocked(apiClient.getConversation).mockResolvedValue(conv({ task_id: '' }))
    const { client } = render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    await settledConversation(client)

    vi.mocked(apiClient.getConversation).mockResolvedValue(conv({ task_id: 'o1' }))
    withTask({ status: 'active' })
    act(() => useConversationStore.getState().ingest({ seq: 3, conversation_id: 'c1', role: 'assistant', kind: 'event', content: '任务已下发', metadata: null, created_at: '' }))
    expect(await screen.findByRole('button', { name: '停止任务' }, { timeout: 3000 })).toBeTruthy()
    expect(tasksClient.getTaskDetail).toHaveBeenCalledWith('o1')
  })

  it('切换 convId 时重置 store 并重新拉取', async () => {
    const { rerender } = render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    await waitFor(() => expect(apiClient.listMessages).toHaveBeenCalledWith('c1'))
    rerender(<Detail convId="c2" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    await waitFor(() => expect(apiClient.listMessages).toHaveBeenCalledWith('c2'))
  })

  it('有 Token 用量时显示 Token / 耗时', async () => {
    vi.mocked(tasksClient.getTaskUsage).mockResolvedValue(usageOf({ tokens: { in: 100, out: 50, cached: 0 }, elapsed_ms: 5000 }))
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    expect(await screen.findByText('Token')).toBeTruthy()
    expect(screen.getByText('耗时')).toBeTruthy()
    // 已结束的任务显示服务端给的总耗时，走秒的形态（秒位恒两位，不带小数）
    expect(screen.getByText('5秒')).toBeTruthy()
  })

  // 用量 10 秒才轮询一次，直接显示它的值会一格一格跳。进行中以它为基准在本地走秒。
  it('任务进行中：顶栏的耗时逐秒往下走', async () => {
    vi.useFakeTimers()
    try {
      withTask({ status: 'active' })
      vi.mocked(tasksClient.getTaskUsage).mockResolvedValue(
        usageOf({ tokens: { in: 100, out: 50, cached: 0 }, elapsed_ms: 5000 }),
      )
      render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
      await settleUnderFakeTimers()
      expect(screen.getByText('5秒')).toBeTruthy()

      await act(async () => {
        await vi.advanceTimersByTimeAsync(3000)
      })
      expect(screen.getByText('8秒')).toBeTruthy()
    } finally {
      vi.useRealTimers()
    }
  })

  it('任务结束后耗时停住，显示服务端的总耗时', async () => {
    vi.useFakeTimers()
    try {
      vi.mocked(tasksClient.getTaskUsage).mockResolvedValue(
        usageOf({ tokens: { in: 100, out: 50, cached: 0 }, elapsed_ms: 65000 }),
      )
      render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
      await settleUnderFakeTimers()
      expect(screen.getByText('1分05秒')).toBeTruthy()

      await act(async () => {
        await vi.advanceTimersByTimeAsync(5000)
      })
      expect(screen.getByText('1分05秒')).toBeTruthy()
    } finally {
      vi.useRealTimers()
    }
  })

  it('会话不存在（404，如已删除对话的旧深链）：提示不存在且不提供必然失败的重试', async () => {
    vi.mocked(apiClient.listMessages).mockRejectedValue(new ApiError('GET', 404, '资源不存在'))
    render(<Detail convId="gone" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    expect(await screen.findByText('会话不存在')).toBeTruthy()
    expect(screen.queryByRole('button', { name: '重试' })).toBeNull()
    expect(sseHook.openConversationStream).not.toHaveBeenCalled()
  })

  it('其他加载失败（5xx / 网络）：保留重试入口', async () => {
    vi.mocked(apiClient.listMessages).mockRejectedValue(new ApiError('GET', 503, '服务不可用'))
    render(<Detail convId="c1" source="direct" onStarted={vi.fn()} onRunningChanged={vi.fn()} />)
    expect(await screen.findByText('加载会话失败')).toBeTruthy()
    expect(screen.getByRole('button', { name: '重试' })).toBeTruthy()
  })
})
