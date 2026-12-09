import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import type { TaskSummary } from '@/api/types'
import { ActiveTasks } from './ActiveTasks'

vi.mock('@/api/auth', () => ({ me: vi.fn() }))

function task(id: string): TaskSummary {
  return {
    id,
    goal: `任务 ${id}`,
    target_host: 'target.local',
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
    conversation_id: '',
    scenario: 'pentest',
    scenario_name: '渗透测试',
    scenario_deleted: false,
    finding_count: 0,
    findings_by_severity: {},
    round_count: 1,
    tokens_in: 0,
    tokens_out: 0,
    created_at: '2026-06-10T00:00:00Z',
    ended_at: null,
    ending: '',
    ending_note: '',
  }
}

function renderPanel(pendingApprovals: number, total: number) {
  return render(
    <MemoryRouter>
      <ActiveTasks tasks={[task('t-1')]} total={total} pendingApprovals={pendingApprovals} />
    </MemoryRouter>,
  )
}

describe('进行中的任务（概览区块）的右上角去处', () => {
  it('有待批准的审批时两个去处并列：「待批准 N」去收件箱，「全部」去任务列表——后者不被前者顶掉', () => {
    renderPanel(3, 9)
    const panel = screen.getByRole('region', { name: '进行中的任务' })
    expect(within(panel).getByRole('link', { name: /待批准 3/ })).toHaveAttribute('href', '/approvals')
    expect(within(panel).getByRole('link', { name: /全部/ })).toHaveAttribute('href', '/tasks?status=active')
  })

  it('任务都列出来了就没有「全部」；没有待批准的审批就没有「待批准」（条目自己仍是进任务的链接）', () => {
    renderPanel(0, 1)
    const panel = screen.getByRole('region', { name: '进行中的任务' })
    expect(within(panel).queryByRole('link', { name: /全部/ })).toBeNull()
    expect(within(panel).queryByRole('link', { name: /待批准/ })).toBeNull()
    expect(within(panel).getAllByRole('link')).toHaveLength(1)
  })
})
