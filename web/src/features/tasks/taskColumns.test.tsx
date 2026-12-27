import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'
import type { TaskSummary } from '@/api/types'
import { buildTaskColumns, goalHead } from './taskColumns'

describe('goalHead 任务目标的单行指称', () => {
  it('短目标原样，不画蛇添足地带省略号', () => {
    expect(goalHead('对登录页做注入测试')).toBe('对登录页做注入测试')
  })

  it('长目标截到缺省 24 字并带省略号', () => {
    const long = '对一个非常非常长的目标描述做全面的渗透测试覆盖包括子域与接口'
    const head = goalHead(long)
    expect(head).toBe(`${long.slice(0, 24)}…`)
  })

  it('下拉展开时可放宽上限保留区分度', () => {
    expect(goalHead('一二三四五六七八九', 8)).toBe('一二三四五六七八…')
  })
})

// 列 cell 是纯函数：给行与取值直接渲染它，不经过整张表。
function cellCtx(value: unknown, row: TaskSummary, index = 0) {
  return {
    row: { index, original: row, getValue: () => value },
    getValue: () => value,
  } as never
}
const cellOf = (cols: ReturnType<typeof buildTaskColumns>, id: string) =>
  (cols.find((c) => ((c as { id?: string }).id ?? (c as { accessorKey?: string }).accessorKey) === id) as unknown as { cell: (ctx: never) => ReactNode }).cell

const task = (over: Partial<TaskSummary> = {}): TaskSummary =>
  ({
    id: 't1', status: 'active', paused: false, goal: '测试目标', source: 'manual', scheduled: false,
    assignment_title: '第一批', assignment_index: 1, assignment_total: 3, findings_by_severity: {},
    round_count: 5, tokens_in: 100, tokens_out: 200, created_at: '', pending_approvals: 0,
    ...over,
  }) as TaskSummary

describe('buildTaskColumns 列行为', () => {
  it('序号列按页内偏移编号（task id 不可直显，序号仅定位）', () => {
    const cols = buildTaskColumns(20)
    const { container } = render(<>{cellOf(cols, 'seq')(cellCtx(null, task(), 2))}</>)
    expect(container.textContent).toBe('23')
  })

  it('待批准不替换状态，另起一行叠在状态下面', () => {
    const cols = buildTaskColumns(0)
    const { container } = render(<>{cellOf(cols, 'status')(cellCtx('active', task({ pending_approvals: 2, status: 'active' })))}</>)
    expect(container.textContent).toContain('待批准 2')
    expect(screen.getByText('待批准 2').tagName).toBe('SPAN')
  })

  it('结束时间为空显示占位符，不渲染空时间行', () => {
    const cols = buildTaskColumns(0)
    const { container } = render(<>{cellOf(cols, 'ended_at')(cellCtx('', task({ ended_at: '' })))}</>)
    expect(container.textContent).toBe('—')
  })

  it('定时来源的行带时钟与触发表，非定时不带', () => {
    const cols = buildTaskColumns(0)
    const withCron = render(<>{cellOf(cols, 'source')(cellCtx('manual', task({ scheduled: true, cron: '0 9 * * *' })))}</>)
    expect(withCron.getByLabelText('定时触发')).toBeInTheDocument()

    const plain = render(<>{cellOf(cols, 'source')(cellCtx('manual', task({ scheduled: false })))}</>)
    expect(plain.container.querySelector('[aria-label="定时触发"]')).not.toBeInTheDocument()
  })

  it('进行中的行提供暂停与停止；暂停中的行第一个钮是继续', async () => {
    const user = userEvent.setup()
    const requestControl = vi.fn()
    const cols = buildTaskColumns(0, requestControl)

    const running = render(<>{cellOf(cols, 'actions')(cellCtx(null, task()))}</>)
    await user.click(running.getByRole('button', { name: '暂停任务' }))
    expect(requestControl).toHaveBeenLastCalledWith(expect.objectContaining({ id: 't1' }), 'pause')
    await user.click(running.getByRole('button', { name: '停止任务' }))
    expect(requestControl).toHaveBeenLastCalledWith(expect.objectContaining({ id: 't1' }), 'stop')

    const paused = render(<>{cellOf(cols, 'actions')(cellCtx(null, task({ paused: true })))}</>)
    expect(paused.getByRole('button', { name: '继续任务' })).toBeInTheDocument()
  })

  it('已结束的行操作列留空（不可用的控件稀释可操作行的信号）', () => {
    const cols = buildTaskColumns(0, vi.fn())
    const node = cellOf(cols, 'actions')(cellCtx(null, task({ status: 'completed' })))
    expect(node).toBeNull()
  })
})
