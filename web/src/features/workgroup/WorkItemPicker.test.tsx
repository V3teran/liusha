import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { GraphNode } from '@/api/explorationgraph'
import { useTaskGraph } from '@/features/exploration/useExplorationQueries'
import { useTaskDetail } from '@/features/tasks/useTaskQueries'
import type { PickableNode } from './workItem'
import { MAX_REFS } from './workItem'
import { WorkItemPicker } from './WorkItemPicker'

// 取数 hook 打桩：选择器的正题是列表、搜索、勾选与上限
vi.mock('@/features/tasks/useTaskQueries', () => ({ useTaskDetail: vi.fn() }))
vi.mock('@/features/exploration/useExplorationQueries', () => ({ useTaskGraph: vi.fn() }))
const mTaskDetail = useTaskDetail as unknown as ReturnType<typeof vi.fn>
const mGraph = useTaskGraph as unknown as ReturnType<typeof vi.fn>

const node = (over: Partial<GraphNode> = {}): GraphNode =>
  ({
    id: 'n-1',
    task_id: 't-1',
    kind: 'action',
    content: { instruction: '删除临时目录' },
    state: 'completed',
    created_at: '2026-12-01T08:00:00Z',
    updated_at: '2026-12-01T08:00:00Z',
    source_type: 'planner',
    ...over,
  }) as GraphNode

function picker(over: { selected?: readonly string[]; onToggle?: (n: PickableNode) => void; onDone?: () => void } = {}) {
  const props = { taskId: 't-1', selected: [] as readonly string[], onToggle: vi.fn(), onDone: vi.fn(), ...over }
  render(<WorkItemPicker {...props} />)
  return props
}

const graphResult = (nodes: GraphNode[], over: Record<string, unknown> = {}) => ({
  data: { nodes, edges: [] },
  isPending: false,
  isError: false,
  error: null,
  refetch: vi.fn(),
  ...over,
})

describe('工作项引用选择器', () => {
  beforeEach(() => {
    mTaskDetail.mockReset().mockReturnValue({ data: { status: 'active', paused: false } })
    mGraph.mockReset()
  })

  it('列出图上有主文本的工作项，最新的在前，行上写类别与处境', () => {
    mGraph.mockReturnValue(graphResult([
      node({ id: 'n-old', created_at: '2026-12-01T08:00:00Z' }),
      node({ id: 'n-new', content: { instruction: '重启服务' }, state: 'running', created_at: '2026-12-02T08:00:00Z' }),
      node({ id: 'n-hyp', kind: 'observation', state: undefined, content: { statement: '目录里还有测试文件' }, verification_status: 'confirmed', created_at: '2026-12-01T09:00:00Z' }),
      node({ id: 'n-empty', content: { instruction: '   ' }, created_at: '2026-12-03T08:00:00Z' }),
    ]))
    picker()
    // 任务在跑时图按活跃模式取
    expect(mGraph).toHaveBeenCalledWith('t-1', true)
    const rows = screen.getAllByRole('button').filter((b) => b.getAttribute('aria-pressed') !== null)
    expect(rows).toHaveLength(3)
    expect(rows[0].textContent).toContain('重启服务')
    expect(rows[0].textContent).toContain('动作 · 执行中')
    expect(rows[1].textContent).toContain('假设 · 已坐实')
    expect(rows[2].textContent).toContain('删除临时目录')
    // 没有主文本的节点不列
    expect(screen.queryByRole('button', { name: /重启服务.*删除临时目录/s })).toBeNull()
  })

  it('图上还没有可引用的工作项时如实说', () => {
    mGraph.mockReturnValue(graphResult([node({ content: { instruction: '' } })]))
    picker()
    expect(screen.getByText('这个任务的探索图上还没有可引用的工作项')).toBeInTheDocument()
  })

  it('按标题搜（不分大小写），没有匹配时如实说', async () => {
    const user = userEvent.setup()
    mGraph.mockReturnValue(graphResult([node(), node({ id: 'n-2', content: { instruction: 'Reboot The Server' } })]))
    picker()
    await user.type(screen.getByLabelText('搜索工作项'), 'reboot')
    expect(screen.getByRole('button', { name: /Reboot The Server/ })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /删除临时目录/ })).toBeNull()

    await user.type(screen.getByLabelText('搜索工作项'), 'zzz')
    expect(screen.getByText('没有匹配的工作项')).toBeInTheDocument()
  })

  it('点一行选中并回调那个节点；已选中的行按按下态显示，再点取消', async () => {
    const user = userEvent.setup()
    mGraph.mockReturnValue(graphResult([node(), node({ id: 'n-2', content: { instruction: '重启服务' } })]))
    const props = picker({ selected: ['n-1'] })
    const chosen = screen.getByRole('button', { name: /删除临时目录/ })
    expect(chosen.getAttribute('aria-pressed')).toBe('true')
    const other = screen.getByRole('button', { name: /重启服务/ })
    expect(other.getAttribute('aria-pressed')).toBe('false')

    await user.click(other)
    expect(props.onToggle).toHaveBeenCalledWith(expect.objectContaining({ id: 'n-2', title: '重启服务' }))
    await user.click(chosen)
    expect(props.onToggle).toHaveBeenLastCalledWith(expect.objectContaining({ id: 'n-1' }))
  })

  it('引用到 10 条上限：没选中的行禁用并写明上限，已选中的不受影响', () => {
    mGraph.mockReturnValue(graphResult([node(), node({ id: 'n-2', content: { instruction: '重启服务' } })]))
    picker({ selected: Array.from({ length: MAX_REFS }, (_, i) => `picked-${i}`) })
    expect(screen.getByText(`已选 ${MAX_REFS}/${MAX_REFS}`)).toBeInTheDocument()
    const full = screen.getByRole('button', { name: /删除临时目录/ })
    expect(full).toBeDisabled()
    expect(full.getAttribute('title')).toBe(`一条消息至多引用 ${MAX_REFS} 个工作项`)
    expect(screen.getByRole('button', { name: /重启服务/ })).toBeDisabled()
  })

  it('点完成收起；Escape 也收起且不让冒泡把外面的弹层一起关掉', () => {
    mGraph.mockReturnValue(graphResult([node()]))
    const props = picker()
    fireEvent.click(screen.getByRole('button', { name: '完成' }))
    expect(props.onDone).toHaveBeenCalledTimes(1)

    const group = screen.getByRole('group', { name: '选择引用的工作项' })
    fireEvent.keyDown(group, { key: 'Escape' })
    expect(props.onDone).toHaveBeenCalledTimes(2)
  })

  it('图加载失败给重试', async () => {
    const user = userEvent.setup()
    const refetch = vi.fn()
    mGraph.mockReturnValue(graphResult([], { data: undefined, isError: true, error: new Error('boom'), refetch }))
    picker()
    await user.click(screen.getByRole('button', { name: '重试' }))
    expect(refetch).toHaveBeenCalledTimes(1)
  })
})
