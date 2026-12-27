import type { ReactNode } from 'react'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { TrafficSummary } from '@/api/types'
import { dateOnly, clockTime, fullTime } from '@/lib/format'
import { buildTrafficColumns } from './trafficColumns'

// 列定义是纯函数工厂：结构直接断言；单元格把 cell 函数用最小上下文调出来渲染。
type Column = ReturnType<typeof buildTrafficColumns>[number]

const columnId = (c: Column) => c.id ?? (c as { accessorKey?: string }).accessorKey

function row(over: Partial<TrafficSummary> = {}): TrafficSummary {
  return {
    id: 321,
    host: 'api.example.com',
    method: 'POST',
    path: '/v1/login',
    url: 'https://api.example.com/v1/login',
    content_type: 'application/json',
    status_code: 200,
    resp_len: 2048,
    captured_at: '2026-03-04T05:06:07Z',
    ...over,
  }
}

// cell 实际只消费这个子集（CellContext 的形状裁剪），不需要真正的表格实例。
interface CellCtx {
  getValue: () => unknown
  row: { original: TrafficSummary; index: number }
  table: { options: { meta: unknown } }
}

function renderCell(column: Column, v: TrafficSummary) {
  cleanup()
  const ctx: CellCtx = {
    getValue: () => (v as unknown as Record<string, unknown>)[(column as { accessorKey?: string }).accessorKey ?? ''],
    row: { original: v, index: 0 },
    table: { options: { meta: {} } },
  }
  const view = (column.cell as unknown as (c: CellCtx) => ReactNode)(ctx as never)
  render(view)
}

describe('trafficColumns 列结构', () => {
  it('多主机时八个列：主机排在 URL 前面（主机 → URL 阅读顺序）', () => {
    const cols = buildTrafficColumns(true)
    expect(cols.map(columnId)).toEqual(['id', 'captured_at', 'method', 'status_code', 'host', 'url', 'content_type', 'resp_len'])
    expect(cols.map((c) => c.header as string)).toEqual(['#', '时间', '方法', '状态', '主机', 'URL', '类型', '长度'])
  })

  it('单一主机时主机列裁撤（每行重复同值是噪声）', () => {
    expect(buildTrafficColumns(false).map(columnId)).toEqual(['id', 'captured_at', 'method', 'status_code', 'url', 'content_type', 'resp_len'])
  })
})

describe('trafficColumns 单元格', () => {
  beforeEach(() => {
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText: vi.fn().mockResolvedValue(undefined) },
      configurable: true,
    })
  })

  it('# 列直显抓包序号，时间列日期在上、时分秒在下', () => {
    const v = row()
    renderCell(buildTrafficColumns(true)[0], v)
    expect(screen.getByText('321')).toBeTruthy()

    renderCell(buildTrafficColumns(true)[1], v)
    expect(screen.getByText(dateOnly(v.captured_at))).toBeTruthy()
    expect(screen.getByText(clockTime(v.captured_at))).toBeTruthy()
    expect(screen.getByTitle(fullTime(v.captured_at))).toBeTruthy()
  })

  it('方法与状态为空时给占位符，不显示 0 或空串', () => {
    renderCell(buildTrafficColumns(true)[2], row({ method: '' }))
    expect(screen.getByText('—')).toBeTruthy()
    renderCell(buildTrafficColumns(true)[3], row({ status_code: 0 }))
    expect(screen.getByText('—')).toBeTruthy()
    expect(screen.queryByText('0')).toBeNull()
  })

  it('URL 缺省时退化显示 path（旧数据兜底），复制取实际展示值', async () => {
    const writeText = navigator.clipboard.writeText as ReturnType<typeof vi.fn>
    const v = row({ url: '', path: '/v1/legacy' })
    renderCell(buildTrafficColumns(true)[5], v)
    expect(screen.getByTitle('/v1/legacy')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: '复制' }))
    expect(writeText).toHaveBeenCalledWith('/v1/legacy')
    expect(await screen.findByRole('button', { name: '已复制' })).toBeTruthy()
  })

  it('主机为空时显示占位且没有复制按钮（没东西可复制）', () => {
    renderCell(buildTrafficColumns(true)[4], row({ host: '' }))
    expect(screen.getByText('—')).toBeTruthy()
    expect(screen.queryByRole('button', { name: '复制' })).toBeNull()
  })

  it('长度列按人类可读字节显示', () => {
    renderCell(buildTrafficColumns(true)[7], row({ resp_len: 2048 }))
    expect(screen.getByText('2.0 KB')).toBeTruthy()
    renderCell(buildTrafficColumns(true)[7], row({ resp_len: 0 }))
    expect(screen.getByText('0 B')).toBeTruthy()
  })

  it('长文本单元格有复制按钮，点击复制全文', async () => {
    const writeText = navigator.clipboard.writeText as ReturnType<typeof vi.fn>
    const v = row()
    renderCell(buildTrafficColumns(true)[4], v)
    expect(screen.getByTitle(v.host)).toBeTruthy()
    fireEvent.click(screen.getByRole('button', { name: '复制' }))
    expect(writeText).toHaveBeenCalledWith(v.host)
  })
})
