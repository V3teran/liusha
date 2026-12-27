import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { TrafficSummary } from '@/api/types'
import { TrafficTable } from './TrafficTable'

function row(over: Partial<TrafficSummary> = {}): TrafficSummary {
  return {
    id: 1,
    host: 'api.example.com',
    method: 'GET',
    path: '/v1/login',
    url: 'https://api.example.com/v1/login',
    content_type: 'application/json',
    status_code: 200,
    resp_len: 512,
    captured_at: '2026-01-01T00:00:00Z',
    ...over,
  }
}

function renderTable(over: Partial<Parameters<typeof TrafficTable>[0]> = {}) {
  const props = {
    rows: [row(), row({ id: 2, method: 'POST', path: '/v1/scan', host: 'other.example.com', status_code: 404 })],
    loading: false,
    hasFilter: false,
    showHost: true,
    selectedId: null,
    onRowClick: vi.fn(),
    ...over,
  }
  const view = render(<TrafficTable {...props} />)
  return { props, unmount: view.unmount }
}

describe('TrafficTable', () => {
  it('多主机时显示主机列，行读屏名带方法与路径', () => {
    const { unmount } = renderTable()
    expect(screen.getByRole('columnheader', { name: '主机' })).toBeTruthy()
    expect(screen.getByRole('row', { name: '查看流量详情 GET /v1/login' })).toBeTruthy()
    expect(screen.getByRole('row', { name: '查看流量详情 POST /v1/scan' })).toBeTruthy()
    unmount()

    // 单一主机：主机列裁撤
    cleanup()
    renderTable({ showHost: false })
    expect(screen.queryByRole('columnheader', { name: '主机' })).toBeNull()
  })

  it('点击行交给 onRowClick（详情面板的数据源）', () => {
    const { props } = renderTable({ showHost: false })
    fireEvent.click(screen.getByRole('row', { name: '查看流量详情 POST /v1/scan' }))
    expect(props.onRowClick).toHaveBeenCalledWith(props.rows[1])
  })

  it('选中行带 aria-selected（刷新或后退回来选中态可核实）', () => {
    renderTable({ selectedId: 1 })
    expect(screen.getByRole('row', { name: '查看流量详情 GET /v1/login' }).getAttribute('aria-selected')).toBe('true')
    expect(screen.getByRole('row', { name: '查看流量详情 POST /v1/scan' }).getAttribute('aria-selected')).toBe('false')
  })

  it('空数据：没有筛选时给代理接入的说明；有筛选时提示放宽条件', () => {
    const { unmount } = renderTable({ rows: [] })
    expect(screen.getByText('暂无代理流量')).toBeTruthy()
    expect(screen.getByText(/设置浏览器代理并安装根证书/)).toBeTruthy() // PROXY_SETUP_HINT
    unmount()

    cleanup()
    renderTable({ rows: [], hasFilter: true })
    expect(screen.getByText('没有匹配的代理流量')).toBeTruthy()
  })

  it('加载中渲染骨架，不渲染数据行', () => {
    renderTable({ rows: [], loading: true })
    expect(document.querySelectorAll('.animate-pulse').length).toBeGreaterThan(0)
    expect(screen.queryByRole('row', { name: /查看流量详情/ })).toBeNull()
  })
})
