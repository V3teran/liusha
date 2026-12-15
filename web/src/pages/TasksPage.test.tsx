import { afterEach, describe, expect, it, vi, beforeEach } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { TasksPage } from './TasksPage'
import { getTaskDetail, listTasks } from '@/api/tasks'
import { listSchedules } from '@/api/schedules'
import type { TaskSummary } from '@/api/types'

vi.mock('@/api/tasks', () => ({
  listTasks: vi.fn(),
  getTaskDetail: vi.fn(),
  createTasks: vi.fn(),
}))

vi.mock('@/api/conversations', () => ({
  getConversation: vi.fn(async (id: string) => ({ id, title: '登录页越权排查', task_id: 't-1' })),
}))

vi.mock('@/api/schedules', () => ({
  listSchedules: vi.fn(),
  setScheduleEnabled: vi.fn(),
  deleteSchedule: vi.fn(),
}))

const mList = listTasks as unknown as ReturnType<typeof vi.fn>
const mSchedules = listSchedules as unknown as ReturnType<typeof vi.fn>
const mDetail = getTaskDetail as unknown as ReturnType<typeof vi.fn>

function task(o: Partial<TaskSummary> = {}): TaskSummary {
  return {
    id: 't-1',
    goal: 'DVWA 渗透测试',
    target_host: 'dvwa.local',
    status: 'active',
    paused: false,
    assignment_id: 'a-1',
    assignment_title: '批次 A',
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
    created_at: '2026-06-10T00:00:00Z',
    ended_at: null,
    ending: '',
    ending_note: '',
    ...o,
  }
}

// 模拟浏览器后退与地址栏（MemoryRouter 的历史栈）
function HistoryProbe() {
  const navigate = useNavigate()
  const location = useLocation()
  return (
    <>
      <button type="button" onClick={() => navigate(-1)}>
        浏览器后退
      </button>
      <output data-testid="location">{location.search}</output>
    </>
  )
}

function renderPage(initialEntries: string[] = ['/tasks']) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={initialEntries}>
        <TasksPage />
        <HistoryProbe />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('TasksPage（任务模块）', () => {
  afterEach(() => vi.unstubAllGlobals())
  beforeEach(() => {
    mList.mockReset()
    mDetail.mockReset()
  })

  it('挂载拉取任务列表并渲染行（目标可见）', async () => {
    mList.mockResolvedValue({
      items: [task(), task({ id: 't-2', goal: 'BAC 越权检测', status: 'completed' })],
      total: 2,
      page: 1,
      size: 20,
    })
    renderPage()

    expect(await screen.findByText('DVWA 渗透测试')).toBeTruthy()
    expect(screen.getByText('BAC 越权检测')).toBeTruthy()
    expect(mList).toHaveBeenCalled()
  })

  // 待批准不替换运行状态：有事等人批准时其余工作照常推进，两枚徽章并列；已结束的任务不提示
  it('有待批准的任务在状态下另挂「待批准 N」，运行状态照常显示', async () => {
    mList.mockResolvedValue({
      items: [task({ pending_approvals: 2 }), task({ id: 't-2', goal: '已结束', status: 'completed', pending_approvals: 1 })],
      total: 2,
      page: 1,
      size: 20,
    })
    renderPage()
    await screen.findByText('已结束')
    const row = screen.getByText('DVWA 渗透测试').closest('tr')!
    expect(within(row).getByText('运行中')).toBeTruthy()
    expect(within(row).getByText('待批准 2')).toBeTruthy()
    expect(screen.queryByText('待批准 1')).toBeNull()
  })

  // 发现列不显示总数，写成一串按 严重 / 高危 / 中危 / 低危 / 信息 排列的五个数（各档用它自己的颜色，
  // 0 也占位）；表头的悬停提示写出这个顺序。
  it('发现列是 1/3/2/1/1：五个档各一个数，为 0 的档照样占位', async () => {
    mList.mockResolvedValue({
      items: [
        task({ finding_count: 8, findings_by_severity: { critical: 1, high: 3, medium: 2, low: 1, info: 1 } }),
        task({ id: 't-2', goal: '没有发现的目标', finding_count: 0, findings_by_severity: {} }),
      ],
      total: 2,
      page: 1,
      size: 20,
    })
    renderPage()
    await screen.findByText('没有发现的目标')
    const tally = screen.getByTitle('严重 1 / 高危 3 / 中危 2 / 低危 1 / 信息 1')
    expect(tally.textContent).toMatch(/^1\/3\/2\/1\/1严重 1 \/ 高危 3 \/ 中危 2 \/ 低危 1 \/ 信息 1$/)
    // 有发现的那几档着色（等级色向正文色混 15%，压在选中行的淡底上对比度也够）；没有发现的任务是 0/0/0/0/0
    const digits = within(tally).getAllByText(/^\d$/)
    expect(digits).toHaveLength(5)
    expect(digits[0].getAttribute('style')).toContain('color-mix(in oklab, var(--sev-critical) 85%, var(--text))')
    expect(digits[1].getAttribute('style')).toContain('--sev-high')
    expect(screen.getByTitle('严重 0 / 高危 0 / 中危 0 / 低危 0 / 信息 0')).toBeTruthy()
    expect(screen.queryByText(/^8$/)).toBeNull()
    expect(screen.getByRole('columnheader', { name: '发现' }).getAttribute('title')).toContain('严重 / 高危 / 中危 / 低危 / 信息')
  })

  // 轮数与 Token 并在「进度」一列、上下两行，不再各占一列：省下的宽度让给了目标列。
  it('进度列：上面一行轮数，下面一行输入与输出的 Token，还没有用量时写 —', async () => {
    mList.mockResolvedValue({
      items: [task({ round_count: 6, tokens_in: 76609, tokens_out: 9620 }), task({ id: 't-2', goal: '刚下发的任务', round_count: 0 })],
      total: 2,
      page: 1,
      size: 20,
    })
    renderPage()
    await screen.findByText('刚下发的任务')
    expect(screen.queryByRole('columnheader', { name: 'Token' })).toBeNull()
    const row = screen.getByText('DVWA 渗透测试').closest('tr')!
    const cell = within(row).getByText('6 轮').closest('td')!
    expect(within(row).getByText('6 轮').getAttribute('title')).toBe('已推理 6 轮')
    expect(within(cell).getByTitle('输入 76,609 · 输出 9,620')).toBeTruthy()
    const fresh = screen.getByText('刚下发的任务').closest('tr')!
    const freshCell = within(fresh).getByText('0 轮').closest('td')!
    expect(within(freshCell).getByText('—')).toBeTruthy()
  })

  it('从对话跳来：列表只剩这个对话的任务并打开详情，筛选栏显示对话标题，可清除', async () => {
    mList.mockImplementation(async (_p: number, _s: number, f?: { conversation?: string }) =>
      f?.conversation
        ? { items: [task()], total: 1, page: 1, size: 20 }
        : { items: [task(), task({ id: 't-2', goal: 'BAC 越权检测' })], total: 2, page: 1, size: 20 },
    )
    mDetail.mockResolvedValue(task())
    const user = userEvent.setup()
    renderPage(['/tasks?conversation=c-7&selected=t-1'])

    await waitFor(() => expect(mList).toHaveBeenCalledWith(1, expect.any(Number), expect.objectContaining({ conversation: 'c-7' })))
    expect(await screen.findByLabelText('关闭详情')).toBeTruthy()
    expect(screen.queryByText('BAC 越权检测')).toBeNull()

    await user.click(await screen.findByRole('button', { name: /^清除范围（对话：登录页越权排查）/ }))
    expect(await screen.findByText('BAC 越权检测')).toBeTruthy()
  })

  it('从发现等页面跳来：按任务限定，筛选栏显示任务目标', async () => {
    mList.mockResolvedValue({ items: [task()], total: 1, page: 1, size: 20 })
    mDetail.mockResolvedValue(task())
    renderPage(['/tasks?task=t-1'])
    await waitFor(() => expect(mList).toHaveBeenCalledWith(1, expect.any(Number), expect.objectContaining({ task: 't-1' })))
    expect(await screen.findByRole('button', { name: /^清除范围（任务：DVWA 渗透测试）/ })).toBeTruthy()
  })

  // 打开的任务写在 URL：刷新、跳走再后退都还原；打开是一步操作，后退即关闭。
  it('点行打开详情写入 ?selected=，后退关闭详情；带 ?selected= 进页直接打开', async () => {
    mList.mockResolvedValue({ items: [task(), task({ id: 't-2', goal: 'BAC 越权检测' })], total: 2, page: 1, size: 20 })
    mDetail.mockImplementation(async (id: string) => task({ id }))
    stubViewport(1440)
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByText('BAC 越权检测'))
    expect(screen.getByTestId('location').textContent).toBe('?selected=t-2')
    expect(await screen.findByLabelText('关闭详情')).toBeTruthy()

    await user.click(screen.getByRole('button', { name: '浏览器后退' }))
    await waitFor(() => expect(screen.queryByLabelText('关闭详情')).toBeNull())
    expect(screen.getByTestId('location').textContent).toBe('')
  })

  it('窄屏：详情由 ?selected= 决定，后退回到列表', async () => {
    mList.mockResolvedValue({ items: [task()], total: 1, page: 1, size: 20 })
    mDetail.mockResolvedValue(task())
    stubViewport(390)
    const user = userEvent.setup()
    renderPage(['/tasks', '/tasks?selected=t-1'])
    expect(await screen.findByLabelText('关闭详情')).toBeTruthy()
    expect(screen.queryByRole('search', { name: '任务筛选' })).toBeNull()
    await user.click(screen.getByRole('button', { name: '浏览器后退' }))
    expect(await screen.findByRole('search', { name: '任务筛选' })).toBeTruthy()
  })

  // 搜索匹配看得见的字段：目标与批次名（批次 ID 界面上不显示）。
  it('搜索框按目标或批次名检索', async () => {
    mList.mockResolvedValue({ items: [task()], total: 1, page: 1, size: 20 })
    renderPage()
    expect(await screen.findByRole('textbox', { name: '搜索目标或批次名' })).toBeTruthy()
  })

  it('点击行打开右侧详情板（行数据先撑住，详情请求按 id 发出）', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValue({ items: [task()], total: 1, page: 1, size: 20 })
    mDetail.mockResolvedValue(task())
    renderPage()

    await user.click(await screen.findByText('DVWA 渗透测试'))

    // 详情板出现（关闭按钮唯一锚点），并按 id 拉全量详情
    await screen.findByLabelText('关闭详情')
    await waitFor(() => expect(mDetail).toHaveBeenCalledWith('t-1'))
  })

  it('页头「定时模板」打开模板管理抽屉', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValue({ items: [task()], total: 1, page: 1, size: 20 })
    mSchedules.mockResolvedValue([])
    renderPage()

    await user.click(await screen.findByRole('button', { name: '定时模板' }))
    expect(await screen.findByRole('dialog', { name: '定时模板' })).toBeTruthy()
    expect(await screen.findByText('暂无定时模板')).toBeTruthy()
  })

  it('定时任务详情的「定时」标记打开抽屉并定位到来源模板', async () => {
    const user = userEvent.setup()
    Element.prototype.scrollIntoView = vi.fn()
    const scheduled = task({ scheduled: true, schedule_id: 's-9', cron: '0 4 * * *' })
    mList.mockResolvedValue({ items: [scheduled], total: 1, page: 1, size: 20 })
    mDetail.mockResolvedValue(scheduled)
    mSchedules.mockResolvedValue([
      { id: 's-9', title: '夜间复扫', description: '', cron: '0 4 * * *', enabled: true, briefs: ['b'],
        next_run_at: null, last_run_at: null, created_at: '2026-11-11T00:00:00Z' },
    ])
    renderPage()

    await user.click(await screen.findByText('DVWA 渗透测试'))
    await user.click(await screen.findByRole('button', { name: /定时 · 查看模板/ }))
    const card = (await screen.findByText('夜间复扫')).closest('article')!
    expect(card).toHaveAttribute('aria-current', 'true')
  })

  it('列表请求失败时展示错误信息', async () => {
    mList.mockRejectedValue(new Error('GET 500: 数据库不可用'))
    renderPage()

    expect(await screen.findByText(/GET 500: 数据库不可用/)).toBeTruthy()
  })
})

// 按视口宽度模拟 matchMedia（只解析 min-width 断点）。
function stubViewport(width: number) {
  vi.stubGlobal(
    'matchMedia',
    vi.fn((q: string) => ({
      matches: Number(/min-width:\s*(\d+)px/.exec(q)?.[1] ?? 0) <= width,
      addEventListener: () => {},
      removeEventListener: () => {},
    })),
  )
}

describe('TasksPage 窄屏（< 768）详情独占', () => {
  beforeEach(() => {
    mList.mockReset()
    mDetail.mockReset()
    mList.mockResolvedValue({ items: [task()], total: 1, page: 1, size: 20 })
    mDetail.mockResolvedValue(task())
  })
  afterEach(() => vi.unstubAllGlobals())

  it('打开详情时列表让位（面板 440px 盖不住窄屏），关闭后列表回来', async () => {
    stubViewport(390)
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByText('DVWA 渗透测试'))
    await screen.findByLabelText('关闭详情')
    expect(screen.queryByRole('search', { name: '任务筛选' })).toBeNull()
    await user.click(screen.getByLabelText('关闭详情'))
    expect(await screen.findByRole('search', { name: '任务筛选' })).toBeInTheDocument()
  })

  it('宽屏列表与详情并排', async () => {
    stubViewport(1440)
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByText('DVWA 渗透测试'))
    await screen.findByLabelText('关闭详情')
    expect(screen.getByRole('search', { name: '任务筛选' })).toBeInTheDocument()
  })
})

// 列表与 440px 详情并排要求列表区放得下主列：≥1280 才并排，并排时列表只留主列（序号、状态、
// 目标、发现），其余信息都在旁边的详情里；768–1279 详情是右侧模态抽屉（与发现页同一模式），
// 背景不可交互——不会有被遮住却仍能聚焦的分页器与操作钮（WCAG 2.4.11）。
// 原先 768 起就并排，1024 宽度下列表区只剩约 300px，筛选栏与表格都挤坏了。
describe('TasksPage 列表与详情的三档布局', () => {
  const headers = () => screen.getAllByRole('columnheader').map((h) => h.textContent?.trim())
  beforeEach(() => {
    mList.mockReset()
    mDetail.mockReset()
    mList.mockResolvedValue({ items: [task()], total: 1, page: 1, size: 20 })
    mDetail.mockResolvedValue(task())
  })
  afterEach(() => vi.unstubAllGlobals())

  it('≥1280 并排：列表只留主列，关闭详情后恢复全部列', async () => {
    stubViewport(1440)
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByText('DVWA 渗透测试'))
    await screen.findByLabelText('关闭详情')
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(headers()).toEqual(['#', '状态', '目标', '发现'])
    await user.click(screen.getByLabelText('关闭详情'))
    await waitFor(() => expect(headers()).toContain('批次'))
  })

  it('768–1279 抽屉：详情是模态对话框，Esc 关闭后焦点回到打开它的行', async () => {
    stubViewport(1024)
    const user = userEvent.setup()
    renderPage()
    const row = (await screen.findByText('DVWA 渗透测试')).closest('tr') as HTMLElement
    row.focus()
    await user.keyboard('{Enter}')
    const dialog = await screen.findByRole('dialog', { name: '任务详情' })
    expect(within(dialog).getByLabelText('关闭详情')).toBeInTheDocument()
    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.getByTestId('location').textContent).toBe('')
    expect(document.activeElement).toBe(row)
  })
})
