import { describe, expect, it, vi, beforeEach } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { TaskDetailPane } from './TaskDetailPane'
import type { TaskSummary, TaskUsage } from '@/api/types'
import { adjustTaskGoal, assignTaskAction, getTaskRun, getTaskUsage } from '@/api/tasks'
import { listLogProcesses } from '@/api/logs'
import { getTaskGraph, type GraphNode } from '@/api/explorationgraph'
import { fullTime } from '@/lib/format'

vi.mock('@/api/tasks', () => ({
  controlTask: vi.fn(),
  adjustTaskGoal: vi.fn(async () => ({})),
  assignTaskAction: vi.fn(async () => ({ id: 'a-new' })),
  getTaskUsage: vi.fn(),
  getTaskRun: vi.fn(),
}))

vi.mock('@/api/logs', () => ({ listLogProcesses: vi.fn() }))

vi.mock('@/api/explorationgraph', () => ({
  getTaskGraph: vi.fn(),
  getTaskSettlement: vi.fn(async () => ({
    results: 1,
    closed_leads: { moot: 2 },
    closed_directions: { reached: 1 },
    settled_hypotheses: null,
    disputed: [{ id: 'l9', statement: '上传目录可写', kind: 'moot', reason: '目标已有答案', objection: '目标要查全，这条还没走过' }],
    outstanding: { leads: [], directions: [{ id: 'd1', statement: '查文件上传' }], hypotheses: [], actions: [] },
  })),
}))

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

function renderPane(task: TaskSummary) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <TaskDetailPane task={task} loading={false} error="" onRetry={vi.fn()} onClose={vi.fn()} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

function makeTask(overrides: Partial<TaskSummary> = {}): TaskSummary {
  return {
    id: 't-1',
    goal: '测试本地靶机',
    target_host: 'target.local',
    status: 'active',
    paused: false,
    assignment_id: 'a-1',
    assignment_title: '批次',
    batch_constraints: '',
    pending_approvals: 0,
    assignment_index: 1,
    assignment_total: 1,
    source: 'direct',
    scheduled: false,
    schedule_id: '',
    cron: '',
    conversation_id: 'c-1',
    scenario: 'pentest',
    scenario_name: '渗透测试',
    scenario_deleted: false,
    finding_count: 2,
    findings_by_severity: { high: 2 },
    round_count: 5,
    tokens_in: 0,
    tokens_out: 0,
    created_at: '2026-01-01T00:00:00Z',
    ended_at: null,
    ending: '',
    ending_note: '',
    ...overrides,
  }
}

describe('TaskDetailPane', () => {
  beforeEach(() => {
    vi.mocked(getTaskGraph).mockReset()
    vi.mocked(getTaskUsage).mockResolvedValue(usageOf())
    vi.mocked(getTaskRun).mockReset().mockResolvedValue(null)
    vi.mocked(listLogProcesses).mockResolvedValue({ processes: [] })
  })

  // 多副本：这一轮落在哪个副本上，链到它所属组件的日志、按任务编号搜好
  it('执行进程：写明跑这一轮的进程，链到这个任务的日志', async () => {
    vi.mocked(getTaskRun).mockResolvedValue({
      id: 'r-1', status: 'running', process: 'runner-2', created_at: '2026-01-01T00:00:00Z', heartbeat_at: null,
    })
    vi.mocked(listLogProcesses).mockResolvedValue({
      processes: [{ name: 'runner-2', component: 'runner', size_bytes: 1, mod_time: '2026-01-01T00:00:00Z', instances: [] }],
    })
    renderPane(makeTask())
    const link = await screen.findByRole('link', { name: 'runner-2' })
    expect(link).toHaveAttribute('href', '/logs?process=runner&search=t-1')
  })

  it('执行进程：还没被领取时写等待；日志文件不在时只写名字', async () => {
    vi.mocked(getTaskRun).mockResolvedValue({
      id: 'r-1', status: 'pending', process: '', created_at: '2026-01-01T00:00:00Z', heartbeat_at: null,
    })
    const pending = renderPane(makeTask())
    expect(await screen.findByText('等待 runner 领取')).toBeTruthy()
    pending.unmount()

    vi.mocked(getTaskRun).mockResolvedValue({
      id: 'r-1', status: 'running', process: 'runner-2', created_at: '2026-01-01T00:00:00Z', heartbeat_at: null,
    })
    renderPane(makeTask())
    expect(await screen.findByText('runner-2')).toBeTruthy()
    expect(screen.queryByRole('link', { name: 'runner-2' })).toBeNull()
  })

  it('已结束的任务不显示执行进程', async () => {
    renderPane(makeTask({ status: 'completed', ended_at: '2026-01-01T01:00:00Z' }))
    await screen.findByText('任务信息')
    expect(screen.queryByText('执行进程')).toBeNull()
    expect(getTaskRun).not.toHaveBeenCalled()
  })

  it('跳转区排在任务信息之前：从任务去对话、探索图与发现是最先用到的出口', () => {
    renderPane(makeTask())
    const jump = screen.getByRole('heading', { name: '跳转' })
    const info = screen.getByRole('heading', { name: '任务信息' })
    expect(jump.compareDocumentPosition(info) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    for (const name of ['工作群', '探索图', '发现']) {
      expect(screen.getByRole('link', { name: new RegExp(name) })).toBeTruthy()
    }
    // 发现、探索图都属于任务：按任务 ID 跳，不经对话
    expect(screen.getByRole('link', { name: /发现/ }).getAttribute('href')).toBe('/findings?task=t-1')
    expect(screen.getByRole('link', { name: /探索图/ }).getAttribute('href')).toBe('/exploration-graph?task=t-1')
  })

  // 详情一次只看一个任务：状态、来源是纯文字（带颜色点），不套徽章；发现数用气泡（五个严重度的颜色本身就是信息）。
  it('状态与来源是纯文字，不套徽章', () => {
    renderPane(makeTask({ status: 'aborted' }))
    expect(screen.getByText('已中止').tagName).toBe('SPAN')
    expect(screen.getByText('已中止').closest('span')?.className).not.toMatch(/rounded-full/)
    expect(screen.getByText('人工下发').className).toBe('')
  })

  it('发现数用气泡按严重度列出，不再是一个总数', async () => {
    renderPane(makeTask({ finding_count: 3, findings_by_severity: { critical: 1, low: 2 } }))
    expect(await screen.findByText('严重 1')).toBeTruthy()
    expect(screen.getByText('低危 2')).toBeTruthy()
    expect(screen.queryByText('3 个')).toBeNull()
  })

  // 按角色统计的用量排在进度上面：一行一个调用方，登记过的身份在前，其余（历史压缩）在后。
  it('按角色统计的用量在进度上面：一行一个调用方，写明调用了多少次模型、多少次工具', async () => {
    vi.mocked(getTaskUsage).mockResolvedValue(
      usageOf({
        by_role: [
          { role: 'executor', tokens: { in: 800, out: 200, cached: 0 }, llm_calls: 40, llm_latency_ms: 5000, tool_calls: 89, tool_duration_ms: 9000 },
          { role: 'compaction', tokens: { in: 10, out: 1, cached: 0 }, llm_calls: 1, llm_latency_ms: 100, tool_calls: 0, tool_duration_ms: 0 },
          { role: 'planner', tokens: { in: 400, out: 100, cached: 0 }, llm_calls: 14, llm_latency_ms: 2000, tool_calls: 11, tool_duration_ms: 3000 },
        ],
      }),
    )
    renderPane(makeTask({ round_count: 25 }))
    await screen.findByText('规划')
    const agents = screen.getByText('分角色用量')
    const rows = within(agents.parentElement!).getAllByRole('listitem').map((li) => li.textContent)
    expect(rows).toEqual(['规划调用 14 次 · 工具 11 次↑400 ↓100', '执行调用 40 次 · 工具 89 次↑800 ↓200', '压缩调用 1 次 · 工具 0 次↑10 ↓1'])
    const progress = screen.getByText(/^25 轮/)
    expect(agents.compareDocumentPosition(progress) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('耗时与对话页顶栏同一个口径、同一种写法：取用量接口的墙钟', async () => {
    vi.mocked(getTaskUsage).mockResolvedValue(usageOf({ elapsed_ms: 65000 }))
    renderPane(makeTask())
    expect(await screen.findByText('1分05秒')).toBeTruthy()
  })

  it('展开才取图：只列明确更正，按更正时刻倒序列原文、理由与直接依据', async () => {
    const fact = (id: string, statement: string, by: string, at: string): GraphNode => ({
      id, task_id: 't-1', kind: 'observation', source_type: 'executor', content: { statement },
      created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
      fact_corrected: { by_observation: by, reason: `${id} 的理由`, at },
    })
    const first = fact('a', '第一版', 'b', '2026-01-02T08:00:00+08:00')
    const last = fact('b', '第二版', 'missing', '2026-01-02T01:00:00Z')
    const other = { ...first, id: 'c', fact_corrected: undefined, content: { premise_overturned: '第一版' } }
    vi.mocked(getTaskGraph).mockResolvedValueOnce({ nodes: [first, last, other], edges: [] })
    renderPane(makeTask({ conversation_id: '' }))
    const section = within(screen.getByRole('region', { name: '事实更正' }))
    expect(getTaskGraph).not.toHaveBeenCalled()
    fireEvent.click(section.getByRole('button', { name: '查看事实更正' }))
    expect(section.getByRole('status')).toHaveTextContent('加载中')
    const rows = await section.findAllByRole('listitem')
    expect(getTaskGraph).toHaveBeenCalledWith('t-1')
    expect(rows).toHaveLength(2)
    expect(rows[0]).toHaveTextContent('原文：第二版')
    expect(rows[0]).toHaveTextContent(`更正记录时间：${fullTime('2026-01-02T01:00:00Z')}`)
    expect(rows[0]).toHaveTextContent('b 的理由')
    expect(rows[0]).toHaveTextContent('更正依据：missing（当前不可用）')
    expect(within(rows[0]).getAllByRole('link')).toHaveLength(1)
    expect(within(rows[1]).getByRole('link', { name: '原文：第一版' })).toHaveAttribute('href', '/exploration-graph?task=t-1&selected=a')
    expect(within(rows[1]).getByRole('link', { name: '更正依据：第二版' })).toHaveAttribute('href', '/exploration-graph?task=t-1&selected=b')
    fireEvent.click(section.getByRole('button', { name: '收起事实更正' }))
    expect(section.queryByRole('list')).toBeNull()
  })

  it('更正清单读取失败可单独重试，没有更正时明确显示空态', async () => {
    vi.mocked(getTaskGraph).mockRejectedValueOnce(new Error('读取图失败')).mockResolvedValueOnce({ nodes: [], edges: [] })
    renderPane(makeTask({ status: 'completed' }))
    fireEvent.click(screen.getByRole('button', { name: '查看事实更正' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('读取图失败')
    expect(screen.queryByText('暂无事实更正')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: '重试' }))
    expect(await screen.findByText('暂无事实更正')).toBeTruthy()
  })

  it('对话已删除的任务仍可看探索图，只是没有对话入口', () => {
    renderPane(makeTask({ conversation_id: '', finding_count: 0 }))
    expect(screen.getByRole('link', { name: /探索图/ }).getAttribute('href')).toBe('/exploration-graph?task=t-1')
    expect(screen.queryByRole('link', { name: /工作群/ })).toBeNull()
    expect(screen.queryByRole('link', { name: /发现/ })).toBeNull()
  })
})

describe('TaskDetailPane 运行中引导', () => {
  beforeEach(() => vi.clearAllMocks())

  it('调整目标：预填当前目标，提交去首尾空白后的新目标', async () => {
    renderPane(makeTask())
    fireEvent.click(screen.getByRole('button', { name: '调整目标' }))
    const field = screen.getByLabelText('任务目标') as HTMLTextAreaElement
    expect(field.value).toBe('测试本地靶机')
    const save = screen.getByRole('button', { name: '保存目标' }) as HTMLButtonElement
    expect(save.disabled).toBe(true) // 未改动不可提交
    fireEvent.change(field, { target: { value: '  改测注册页  ' } })
    fireEvent.click(save)
    await waitFor(() => expect(adjustTaskGoal).toHaveBeenCalledWith('t-1', '改测注册页'))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  it('指派动作：指令必填，没有档位要选', async () => {
    renderPane(makeTask({ paused: true }))
    fireEvent.click(screen.getByRole('button', { name: '指派动作' }))
    const submit = screen.getByRole('button', { name: '指派' }) as HTMLButtonElement
    expect(submit.disabled).toBe(true)
    fireEvent.change(screen.getByLabelText('指令'), { target: { value: '复测登录接口' } })
    expect(screen.queryByLabelText('优先级')).toBeNull()
    fireEvent.click(submit)
    await waitFor(() => expect(assignTaskAction).toHaveBeenCalledWith('t-1', '复测登录接口'))
  })

  it('已结束的任务不能引导，提示在对话中续接', () => {
    renderPane(makeTask({ status: 'completed', ended_at: '2026-01-01T01:00:00Z' }))
    expect((screen.getByRole('button', { name: '调整目标' }) as HTMLButtonElement).disabled).toBe(true)
    expect((screen.getByRole('button', { name: '指派动作' }) as HTMLButtonElement).disabled).toBe(true)
    expect(screen.getByText('任务已结束，可在工作群中续接')).toBeTruthy()
  })

  it('结束的任务显示结束原因与说明，进行中的不显示', () => {
    const { unmount } = renderPane(
      makeTask({ status: 'aborted', ended_at: '2026-01-01T01:00:00Z', ending: 'timeout', ending_note: 'context_cancelled' }),
    )
    expect(screen.getByText('结束原因')).toBeTruthy()
    expect(screen.getByText('运行超时')).toBeTruthy()
    expect(screen.getByText('context_cancelled')).toBeTruthy()
    unmount()
    // 规划收敛的说明是规划者的收尾理由：单独一行，悬停看全文
    const converged = renderPane(
      makeTask({ status: 'completed', ended_at: '2026-01-01T01:00:00Z', ending: 'converged', ending_note: '目标要的产品与版本已坐实' }),
    )
    expect(screen.getByText('规划收敛')).toBeTruthy()
    expect(screen.getByTitle('目标要的产品与版本已坐实').textContent).toBe('目标要的产品与版本已坐实')
    converged.unmount()
    const budget = renderPane(makeTask({ status: 'completed', ended_at: '2026-01-01T01:00:00Z', ending: 'budget' }))
    expect(screen.getByText('动作预算用尽')).toBeTruthy()
    budget.unmount()
    renderPane(makeTask({ status: 'active' }))
    expect(screen.queryByText('结束原因')).toBeNull()
  })

  it('结算列出关闭的结局与遗留的事', async () => {
    renderPane(makeTask({ status: 'completed', ended_at: '2026-01-01T01:00:00Z', ending: 'budget' }))
    expect(await screen.findByText('遗留的方向（1）')).toBeTruthy()
    expect(screen.getByText('查文件上传')).toBeTruthy()
    expect(screen.getByText('已关闭的线索：已无必要 2')).toBeTruthy()
    expect(screen.getByText('已关闭的方向：达成 1')).toBeTruthy()
  })

  // 监察者提过异议、规划者坚持关闭的逐条列出：关的是什么，双方各自的说法分两行，交给人判断
  it('结算列出有争议的关闭与监察者的异议', async () => {
    renderPane(makeTask({ status: 'completed', ended_at: '2026-01-01T01:00:00Z', ending: 'converged' }))
    expect(await screen.findByText('监察者有异议的关闭（1）')).toBeTruthy()
    expect(screen.getByText('上传目录可写')).toBeTruthy()
    expect(screen.getByText('规划者（已无必要）：目标已有答案')).toBeTruthy()
    expect(screen.getByText('监察者：目标要查全，这条还没走过')).toBeTruthy()
  })
})
