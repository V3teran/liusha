import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { CorpusEntry } from '@/api/corpus'
import { corpusColumns, corpusHitColumns } from './corpusColumns'

function entry(over: Partial<CorpusEntry> = {}): CorpusEntry {
  return {
    id: 'e1',
    code: 'K7',
    title: '显眼位置的 flag 串先当诱饵再验证',
    content: '带 fake 字样的串\n多半是诱饵。',
    scenario: { code: 'ctf', name: 'CTF', deleted: false },
    source: 'agent',
    indexed: true,
    confirmations: 2,
    adoptions: { succeeded: 3, failed: 1 },
    created_at: '2026-11-20T10:00:00Z',
    updated_at: '2026-11-20T11:00:00Z',
    ...over,
  }
}

// 列定义的 cell 是接收表格上下文的函数：给它一个只含本测试所需字段的最小上下文即可直接渲染。
function cellCtx(row: unknown, value?: unknown) {
  return { row: { original: row }, getValue: () => value } as never
}

// 只取测试需要的两个成员：cell 渲染单元格，header 渲染表头。
type AnyColumn = {
  id?: string
  accessorKey?: string
  cell?: (ctx: never) => unknown
  header?: (ctx: never) => unknown
}

function byId(defs: readonly unknown[], id: string): AnyColumn {
  // accessor 列的 id 由 accessorKey 推导，两种形态都认
  return defs.find((d) => (d as AnyColumn).id === id || (d as AnyColumn).accessorKey === id) as AnyColumn
}

describe('corpusColumns 知识列表的单元格', () => {
  it('知识格：编号在前，标题带悬停全文，正文摘要折成一行', () => {
    render(byId(corpusColumns, 'knowledge')!.cell!(cellCtx(entry())) as React.ReactElement)
    expect(screen.getByTitle('K7 显眼位置的 flag 串先当诱饵再验证')).toBeTruthy()
    expect(screen.getByText('K7')).toBeTruthy()
    // 正文里的换行与空白折成一个空格
    expect(screen.getByText('带 fake 字样的串 多半是诱饵。')).toBeTruthy()
  })

  it('范围格：通用、场景名、已删除场景各有各的读法', () => {
    const { rerender } = render(byId(corpusColumns, 'scope')!.cell!(cellCtx(entry({ scenario: null }))) as React.ReactElement)
    expect(screen.getByText('通用')).toBeTruthy()
    rerender(byId(corpusColumns, 'scope')!.cell!(cellCtx(entry())) as React.ReactElement)
    expect(screen.getByText('CTF')).toBeTruthy()
    rerender(byId(corpusColumns, 'scope')!.cell!(cellCtx(entry({ scenario: { code: 'old', name: '', deleted: true } }))) as React.ReactElement)
    expect(screen.getByText('old（场景已删除）')).toBeTruthy()
  })

  it('来源格按来源给中文文案', () => {
    const { rerender } = render(byId(corpusColumns, 'source')!.cell!(cellCtx(entry())) as React.ReactElement)
    expect(screen.getByText('任务沉淀')).toBeTruthy()
    rerender(byId(corpusColumns, 'source')!.cell!(cellCtx(entry({ source: 'expert' }))) as React.ReactElement)
    expect(screen.getByText('人工编写')).toBeTruthy()
  })

  it('印证格：没有印证显示「—」，有则显示数字', () => {
    const { rerender } = render(byId(corpusColumns, 'confirmations')!.cell!(cellCtx(entry({ confirmations: 0 }))) as React.ReactElement)
    expect(screen.getByText('—')).toBeTruthy()
    rerender(byId(corpusColumns, 'confirmations')!.cell!(cellCtx(entry({ confirmations: 2 }))) as React.ReactElement)
    expect(screen.getByText('2')).toBeTruthy()
  })

  it('引用动作格：没有任何采用显示「—」', () => {
    render(byId(corpusColumns, 'adoptions')!.cell!(cellCtx(entry({ adoptions: { succeeded: 0, failed: 0 } }))) as React.ReactElement)
    expect(screen.getByText('—')).toBeTruthy()
  })

  it('引用动作格：有产出与失败分开计数，失败的染警示色', () => {
    render(byId(corpusColumns, 'adoptions')!.cell!(cellCtx(entry())) as React.ReactElement)
    expect(screen.getByText('有产出 3')).toBeTruthy()
    const failed = screen.getByText('失败或无产出 1')
    expect(failed.className).toContain('text-status-error')
  })

  it('更新格：显示月日时分，完整时间在悬停 title 里', () => {
    render(byId(corpusColumns, 'updated_at')!.cell!(cellCtx(entry(), entry().updated_at)) as React.ReactElement)
    // 期望值按渲染端的时区构造（CI 是 UTC，本机是东八区），断言才与时区无关
    const want = new Date('2026-11-20T11:00:00Z')
      .toLocaleString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false })
      .replace(/\//g, '-')
    const cell = screen.getByTitle(want)
    expect(cell.textContent).toMatch(/^\d{2}-\d{2} \d{2}:\d{2}$/)
  })

  it('箭头列的表头给读屏一个「详情」列名', () => {
    const expand = corpusColumns[corpusColumns.length - 1] as AnyColumn
    render(expand.header!({} as never) as React.ReactElement)
    expect(screen.getByText('详情')).toBeTruthy()
  })
})

describe('corpusHitColumns 检索结果的单元格', () => {
  it('得分格保留两位小数', () => {
    const score = corpusHitColumns[0] as AnyColumn
    render(score.cell!(cellCtx(null, 0.4166)) as React.ReactElement)
    expect(screen.getByText('0.42')).toBeTruthy()
  })

  it('得分之外与知识列表同一套单元格：编号、范围、来源都在', () => {
    for (const id of ['knowledge', 'scope', 'source', 'confirmations', 'adoptions']) {
      expect(byId(corpusHitColumns, id)).toBeTruthy()
    }
  })
})
