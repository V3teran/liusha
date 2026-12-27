import { render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { AuditEvent } from '@/api/audit'
import { AuditTable } from './AuditTable'

const ev = (over: Partial<AuditEvent> = {}): AuditEvent => ({
  id: 1,
  actor: 'user:admin',
  action: 'task.create',
  target_kind: 'task',
  target_id: 'task-1',
  metadata: null,
  created_at: '2026-05-01T08:30:00Z',
  ...over,
})

function renderTable(over: { rows?: AuditEvent[]; loading?: boolean; hasFilter?: boolean; startIndex?: number } = {}) {
  return render(
    <AuditTable
      rows={over.rows ?? [ev()]}
      loading={over.loading ?? false}
      hasFilter={over.hasFilter ?? false}
      meta={{ startIndex: over.startIndex ?? 0 }}
    />,
  )
}

describe('AuditTable 操作记录表', () => {
  it('行按流水读法呈现：时间、操作者、中文操作、目标与详情', () => {
    renderTable({
      rows: [
        ev({
          id: 7,
          action: 'task.stop',
          metadata: { reason: '手动停止' },
        }),
      ],
    })
    const table = screen.getByRole('table', { name: '操作记录列表' })
    expect(within(table).getByText('停止任务')).toBeTruthy()
    expect(within(table).getByText('user:admin')).toBeTruthy()
    expect(within(table).getByText('任务')).toBeTruthy()
    expect(within(table).getByText('task-1')).toBeTruthy()
    expect(within(table).getByText('{"reason":"手动停止"}')).toBeTruthy()
    // 时间列给日期与时刻
    expect(within(table).getByText('2026-05-01')).toBeTruthy()
    expect(within(table).getByText(/\d{2}:\d{2}:\d{2}/)).toBeTruthy()
  })

  it('# 列按 startIndex 续排页内序号', () => {
    renderTable({
      rows: [ev({ id: 11 }), ev({ id: 12 })],
      startIndex: 40,
    })
    const table = screen.getByRole('table', { name: '操作记录列表' })
    expect(within(table).getByText('41')).toBeTruthy()
    expect(within(table).getByText('42')).toBeTruthy()
  })

  it('登录失败的动作标出，普通动作不标', () => {
    renderTable({ rows: [ev({ id: 1, action: 'auth.login_failed' }), ev({ id: 2, action: 'auth.login' })] })
    const table = screen.getByRole('table', { name: '操作记录列表' })
    expect(within(table).getByText('登录失败')).toBeTruthy()
    expect(within(table).getByText('登录')).toBeTruthy()
  })

  it('没带元数据的目标详情显示 —', () => {
    renderTable({ rows: [ev({ metadata: null })] })
    expect(screen.getByText('—')).toBeTruthy()
  })

  it('只有编号的详情行内与无附注同样写 —', () => {
    renderTable({ rows: [ev({ metadata: { action_id: '11111111-1111-4111-8111-111111111111' } })] })
    expect(screen.getByText('—')).toBeTruthy()
  })

  it('无数据且有筛选时显示没有匹配，否则显示暂无与来源说明', () => {
    const { rerender } = renderTable({ rows: [], hasFilter: true })
    expect(screen.getByText('没有匹配的操作记录')).toBeTruthy()
    rerender(
      <AuditTable rows={[]} loading={false} hasFilter={false} meta={{ startIndex: 0 }} />,
    )
    expect(screen.getByText('暂无操作记录')).toBeTruthy()
    expect(screen.getByText('登录、任务创建与停止、凭证写删等敏感操作都会记录在这里。')).toBeTruthy()
  })

  it('加载中（空数据）显示骨架行，不出数据', () => {
    renderTable({ rows: [], loading: true })
    expect(screen.queryByText('user:admin')).not.toBeInTheDocument()
    expect(screen.queryByText('停止任务')).not.toBeInTheDocument()
  })
})
