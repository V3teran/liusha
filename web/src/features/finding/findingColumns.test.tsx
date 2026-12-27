import type { ReactNode } from 'react'
import { render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { FindingRow } from '@/api/types'
import { findingColumns } from './findingColumns'

type Column = (typeof findingColumns)[number]

function makeFinding(over: Partial<FindingRow> = {}): FindingRow {
  return {
    id: 'f-1',
    seq: 7,
    severity: 'high',
    summary: '登录接口存在 SQL 注入',
    host: 'example.com',
    class: 'sqli',
    class_name: 'SQL 注入',
    cwe: 'CWE-89',
    source: 'proxy',
    status: 'open',
    created_at: '2026-06-01T00:00:00Z',
    ...over,
  }
}

/** 列配置的键：accessor 列按字段名、display 列按 id。 */
const columnKey = (col: Column) => (col as { accessorKey?: string }).accessorKey ?? (col as { id?: string }).id

/** 直接调列的 cell 函数（它们只用 getValue 与 row.original），挂在一个干净的容器里断言。 */
function renderCell(col: Column, f: FindingRow) {
  const key = (col as { accessorKey?: string }).accessorKey
  const ctx = { getValue: () => (key ? (f as unknown as Record<string, unknown>)[key] : undefined), row: { original: f, index: 0 } } as never
  const node = (col as { cell: (ctx: never) => ReactNode }).cell(ctx)
  return within(render(<>{node}</>).container)
}

describe('findingColumns 发现台账的列', () => {
  it('列的次序与表头固定，最右的详情列只给读屏一个列名', () => {
    expect(findingColumns.map(columnKey)).toEqual(['seq', 'severity', 'summary', 'class', 'location', 'source', 'status', 'expand'])
    expect(findingColumns.filter((c) => 'accessorKey' in c).map((c) => (c as { header: string }).header)).toEqual([
      '#', '严重度', '发现', '类型', '来源', '状态',
    ])
    // display 列的表头按定义渲染
    const locationHeader = findingColumns.find((c) => columnKey(c) === 'location') as { header: string }
    expect(locationHeader.header).toBe('地址')
    render((findingColumns.find((c) => columnKey(c) === 'expand') as unknown as { header: () => ReactNode }).header())
    expect(screen.getByText('详情')).toBeInTheDocument()
  })

  it('严重度与状态都按中文名显示，词表之外的等级原样给出', () => {
    const severityCol = findingColumns.find((c) => columnKey(c) === 'severity') as Column
    expect(renderCell(severityCol, makeFinding({ severity: 'HIGH' })).getByText('高危')).toBeInTheDocument()
    expect(renderCell(severityCol, makeFinding({ severity: 'critical' })).getByText('严重')).toBeInTheDocument()
    expect(renderCell(severityCol, makeFinding({ severity: 'weird' })).getByText('weird')).toBeInTheDocument()
    const statusCol = findingColumns.find((c) => columnKey(c) === 'status') as Column
    expect(renderCell(statusCol, makeFinding({ status: 'false_positive' })).getByText('误报')).toBeInTheDocument()
    expect(renderCell(statusCol, makeFinding({ status: 'accepted' })).getByText('接受风险')).toBeInTheDocument()
  })

  it('摘要是主文本；带处置备注的发现有一枚读屏可读的备注图标', () => {
    const summaryCol = findingColumns.find((c) => columnKey(c) === 'summary') as Column
    expect(renderCell(summaryCol, makeFinding()).getByTitle('登录接口存在 SQL 注入')).toBeInTheDocument()
    expect(renderCell(summaryCol, makeFinding()).queryByLabelText('有处置备注')).toBeNull()
    expect(renderCell(summaryCol, makeFinding({ triage_note: '已通知业务方' })).getByLabelText('有处置备注')).toBeInTheDocument()
  })

  it('类型列的悬停说明带上 CWE 编号，没有编号时只给展示名', () => {
    const classCol = findingColumns.find((c) => columnKey(c) === 'class') as Column
    expect(renderCell(classCol, makeFinding()).getByText('SQL 注入').getAttribute('title')).toBe('SQL 注入 · CWE-89')
    expect(renderCell(classCol, makeFinding({ cwe: '' })).getByText('SQL 注入').getAttribute('title')).toBe('SQL 注入')
  })

  it('地址列按「方法 主机路径」显示，定位不到任何地址时给占位', () => {
    const locationCol = findingColumns.find((c) => columnKey(c) === 'location') as Column
    expect(renderCell(locationCol, makeFinding({ target: { method: 'GET', path: '/login' } })).getByText('GET example.com/login')).toBeInTheDocument()
    expect(renderCell(locationCol, makeFinding({ host: '' })).getByText('—')).toBeInTheDocument()
  })

  it('来源按全站词表显示', () => {
    const sourceCol = findingColumns.find((c) => columnKey(c) === 'source') as Column
    expect(renderCell(sourceCol, makeFinding({ source: 'proxy' })).getByText('代理捕获')).toBeInTheDocument()
    expect(renderCell(sourceCol, makeFinding({ source: 'direct' })).getByText('人工下发')).toBeInTheDocument()
  })
})
