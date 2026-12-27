import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { ModelCallSummary } from '@/api/types'
import { ModelCallTable } from './ModelCallTable'

function row(over: Partial<ModelCallSummary> = {}): ModelCallSummary {
  return {
    id: 11,
    agent_run_id: null,
    task_id: null,
    conversation_id: null,
    assignment_id: null,
    provider: 'openai',
    model: 'gpt-5',
    in_tokens: 100,
    out_tokens: 50,
    cached_tokens: 0,
    latency_ms: 2000,
    finish_reason: 'stop',
    error_message: '',
    error_kind: '',
    role: 'planner',
    created_at: '2026-01-01T00:00:00Z',
    ...over,
  }
}

function renderTable(over: Partial<Parameters<typeof ModelCallTable>[0]> = {}) {
  const props = {
    rows: [row(), row({ id: 12, role: 'executor', model: 'glm-5', provider: 'zhipu' })],
    loading: false,
    hasFilter: false,
    showProvider: false,
    meta: { startIndex: 0 },
    onRowClick: vi.fn(),
    ...over,
  }
  const view = render(<ModelCallTable {...props} />)
  return { props, unmount: view.unmount }
}

// 表身是数据行（首行是表头）
const dataRows = () => screen.getAllByRole('row').slice(1)

describe('ModelCallTable', () => {
  it('列头固定六列，行按序号列从 1 编起（startIndex 口径）', () => {
    const { unmount } = renderTable()
    expect(screen.getByRole('columnheader', { name: '#' })).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: '时间' })).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: '角色' })).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: '模型' })).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: 'Token' })).toBeTruthy()
    expect(screen.getByRole('columnheader', { name: '响应耗时' })).toBeTruthy()
    expect(dataRows().map((r) => r.querySelector('td')?.textContent)).toEqual(['1', '2'])
    unmount()

    cleanup()
    renderTable({ meta: { startIndex: 40 } })
    expect(dataRows().map((r) => r.querySelector('td')?.textContent)).toEqual(['41', '42'])
  })

  it('行可点、键盘可达：点击与 Enter 都交给 onRowClick', () => {
    const { props } = renderTable()
    fireEvent.click(screen.getByRole('row', { name: '查看调用详情 #11' }))
    expect(props.onRowClick).toHaveBeenCalledWith(props.rows[0])

    fireEvent.keyDown(screen.getByRole('row', { name: '查看调用详情 #12' }), { key: 'Enter' })
    expect(props.onRowClick).toHaveBeenCalledWith(props.rows[1])
  })

  it('showProvider 时模型列附 provider；否则不重复显示', () => {
    const { unmount } = renderTable({ showProvider: true })
    expect(screen.getByTitle('glm-5 · zhipu')).toBeTruthy()
    unmount()

    cleanup()
    renderTable({ showProvider: false })
    expect(screen.queryByText('zhipu')).toBeNull()
  })

  it('空数据：没有筛选时说明数据从哪来；有筛选时提示放宽条件', () => {
    const { unmount } = renderTable({ rows: [], hasFilter: false })
    expect(screen.getByText('暂无模型调用记录')).toBeTruthy()
    expect(screen.getByText('任务运行和会话中的每次模型调用都会记录在这里。')).toBeTruthy()
    unmount()

    cleanup()
    renderTable({ rows: [], hasFilter: true })
    expect(screen.getByText('没有匹配的模型调用记录')).toBeTruthy()
  })

  it('加载中渲染骨架，不渲染数据行', () => {
    renderTable({ rows: [], loading: true })
    expect(document.querySelectorAll('.animate-pulse').length).toBeGreaterThan(0)
    expect(screen.queryByRole('row', { name: /查看调用详情/ })).toBeNull()
  })

  it('出错的调用在耗时列内联失败原因（只有整行红底答不了为什么失败）', () => {
    renderTable({ rows: [row({ id: 99, error_message: '配额用尽', error_kind: 'rate_limited', finish_reason: '' })] })
    expect(screen.getByText('限流 · 配额用尽')).toBeTruthy()
  })
})
