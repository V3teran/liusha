import type { ReactNode } from 'react'
import { cleanup, render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { ModelCallSummary } from '@/api/types'
import { dateOnly, clockTime, fullTime } from '@/lib/format'
import { buildModelCallColumns, type ModelCallTableMeta } from './modelCallColumns'

// 列定义是纯函数工厂：结构直接断言，单元格把 cell 函数用最小上下文调出来渲染
// （cell 只消费 getValue / row.original / row.index / table.options.meta，不依赖表格实例）。
type Column = ReturnType<typeof buildModelCallColumns>[number]

const META: ModelCallTableMeta = { startIndex: 40 }

// accessor 列的 id 由 accessorKey 派生（definition 上不落 id 字段）。
const columnId = (c: Column) => c.id ?? (c as { accessorKey?: string }).accessorKey

function row(over: Partial<ModelCallSummary> = {}): ModelCallSummary {
  return {
    id: 7,
    agent_run_id: null,
    task_id: null,
    conversation_id: null,
    assignment_id: null,
    provider: 'openai',
    model: 'gpt-5',
    in_tokens: 1200,
    out_tokens: 300,
    cached_tokens: 0,
    latency_ms: 2000,
    finish_reason: 'stop',
    error_message: '',
    error_kind: '',
    role: 'planner',
    created_at: '2026-01-02T03:04:05Z',
    ...over,
  }
}

// cell 实际只消费这个子集（CellContext 的形状裁剪），不需要真正的表格实例。
interface CellCtx {
  getValue: () => unknown
  row: { original: ModelCallSummary; index: number }
  table: { options: { meta: unknown } }
}

function renderCell(column: Column, v: ModelCallSummary, index = 0, meta: ModelCallTableMeta = META) {
  cleanup()
  const ctx: CellCtx = {
    getValue: () => (v as unknown as Record<string, unknown>)[(column as { accessorKey?: string }).accessorKey ?? ''],
    row: { original: v, index },
    table: { options: { meta } },
  }
  const view = (column.cell as unknown as (c: CellCtx) => ReactNode)(ctx as never)
  render(view)
}

describe('modelCallColumns 列结构', () => {
  it('列顺序固定：# → 时间 → 角色 → 模型 → Token → 响应耗时', () => {
    const cols = buildModelCallColumns(false)
    expect(cols.map(columnId)).toEqual(['seq', 'created_at', 'role', 'model', 'tokens', 'latency'])
    expect(cols.map((c) => c.header as string)).toEqual(['#', '时间', '角色', '模型', 'Token', '响应耗时'])
  })

  it('# 与 Token 列靠右对齐，响应耗时有悬停说明（与表头同一份声明）', () => {
    const cols = buildModelCallColumns(false)
    expect(cols.find((c) => c.id === 'seq')!.meta).toMatchObject({ align: 'right' })
    expect(cols.find((c) => c.id === 'tokens')!.meta).toMatchObject({ align: 'right' })
    expect(cols.find((c) => c.id === 'latency')!.meta).toHaveProperty('headerTitle')
  })

  it('showProvider 只在多种 provider 时附带显示（单 provider 不重复噪声）', () => {
    const v = row()
    renderCell(buildModelCallColumns(false)[3], v)
    expect(screen.queryByText('openai')).toBeNull()

    renderCell(buildModelCallColumns(true)[3], v)
    expect(screen.getByText('openai')).toBeTruthy()
    expect(screen.getByTitle('gpt-5 · openai')).toBeTruthy()
  })
})

describe('modelCallColumns 单元格', () => {
  it('# 列页内序号 = startIndex + 行号 + 1', () => {
    renderCell(buildModelCallColumns(false)[0], row(), 2)
    expect(screen.getByText('43')).toBeTruthy()
  })

  it('时间列日期在上、时分秒在下，悬停给完整时间', () => {
    const v = row()
    renderCell(buildModelCallColumns(false)[1], v)
    expect(screen.getByText(dateOnly(v.created_at))).toBeTruthy()
    expect(screen.getByText(clockTime(v.created_at))).toBeTruthy()
    expect(screen.getByTitle(fullTime(v.created_at))).toBeTruthy()
  })

  it('角色列显示登记过的中文名，没登记的原样显示', () => {
    renderCell(buildModelCallColumns(false)[2], row({ role: 'executor' }))
    expect(screen.getByText('执行')).toBeTruthy()
    renderCell(buildModelCallColumns(false)[2], row({ role: 'custom_role' }))
    expect(screen.getByText('custom_role')).toBeTruthy()
  })

  it('Token 列按 ↑输入 ↓输出 呈现，悬停给精确值', () => {
    renderCell(buildModelCallColumns(false)[4], row({ cached_tokens: 50 }))
    expect(screen.getByTitle('输入 1,200 · 输出 300 · 缓存命中 50')).toBeTruthy()
    expect(screen.getByText(/↑/)).toBeTruthy()
    expect(screen.getByText(/↓/)).toBeTruthy()
  })

  it('正常完成的行没有异常状态行，只有耗时与吞吐', () => {
    renderCell(buildModelCallColumns(false)[5], row({ latency_ms: 2000, out_tokens: 300 }))
    expect(screen.getByText('2.0秒')).toBeTruthy()
    expect(screen.getByText('150.0 Token/秒')).toBeTruthy()
    expect(screen.queryByText('失败')).toBeNull()
    expect(screen.queryByText('截断')).toBeNull()
  })

  it('失败行内联失败标签与错误原文（只有整行红底答不了为什么失败）', () => {
    renderCell(buildModelCallColumns(false)[5], row({ error_message: '上游超时', error_kind: 'server', latency_ms: 800 }))
    expect(screen.getByText('服务端错误 · 上游超时')).toBeTruthy()
    // 失败是异常态，吞吐不再展示（分母不是一次完整的生成）
    expect(screen.queryByText(/Token\/秒/)).toBeNull()
  })

  it('被取消的调用标「已取消」而不是失败', () => {
    renderCell(buildModelCallColumns(false)[5], row({ error_message: 'ctx canceled', error_kind: 'canceled' }))
    expect(screen.getByText('已取消 · ctx canceled')).toBeTruthy()
    expect(screen.queryByText('失败')).toBeNull()
  })

  it('截断的输出内联「截断」，吞吐照常展示', () => {
    renderCell(buildModelCallColumns(false)[5], row({ finish_reason: 'length', latency_ms: 4000, out_tokens: 200 }))
    expect(screen.getByText('截断')).toBeTruthy()
    expect(screen.getByText('50.0 Token/秒')).toBeTruthy()
  })

  it('耗时点按吞吐分档：输出快的长调用落「好」一档（纯耗时会把它判成一般）', () => {
    // 3s 输出 300 token：吞吐 100/s → good；若按纯耗时 3s 只落 warn
    renderCell(buildModelCallColumns(false)[5], row({ latency_ms: 3000, out_tokens: 300 }))
    const dot = document.querySelector('i[aria-hidden]')
    expect(dot?.className).toContain('bg-status-success')
  })

  it('短输出的慢调用按纯耗时判档，不给误导的绿点', () => {
    // 12s 只输出 10 token：吞吐无统计意义，按纯耗时落「差」
    renderCell(buildModelCallColumns(false)[5], row({ latency_ms: 12_000, out_tokens: 10 }))
    const dot = document.querySelector('i[aria-hidden]')
    expect(dot?.className).toContain('bg-status-error')
  })
})
