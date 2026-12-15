import { createColumnHelper } from '@tanstack/react-table'
import { ChevronRight, StickyNote } from 'lucide-react'
import type { FindingRow } from '@/api/types'
import { severityColorOf, severityLabel, severityTextColor } from '@/lib/severity'
import { cn } from '@/lib/utils'
import { sourceColor, sourceLabel } from '@/lib/source'
import { findingLocation } from './findingLocation'
import { findingStatusMeta } from './findingStatus'

const columnHelper = createColumnHelper<FindingRow>()

// 发现台账表的列定义：单点声明，表外壳（列宽/骨架/空态/行交互）走 DataTable 通用组件。
// 设计宽度合计 1126，在 1440 桌面视口内完整放下（DESKTOP_TABLE_BUDGET）；此前合计 1158，
// 最右的「详情」列被挤出可视区。让出的宽度来自实测有富余的三列：序号（三位数 21px）、
// 严重度（两字徽章 52px）、类型（六字 72px），以及摘要让出 8px（摘要折两行、悬停有全文）。
export const findingColumns = [
  columnHelper.accessor('seq', {
    header: '#',
    size: 56,
    meta: { align: 'right' },
    cell: (ctx) => (
      <span className="block text-xs tabular-nums text-text-tertiary">{ctx.getValue()}</span>
    ),
  }),
  columnHelper.accessor('severity', {
    header: '严重度',
    size: 84,
    cell: (ctx) => {
      const sev = ctx.getValue()
      return (
        <span className="inline-flex items-center gap-1.5 text-xs" style={{ color: severityTextColor(sev) }}>
          <i aria-hidden className="h-1.5 w-1.5 rounded-full" style={{ background: severityColorOf(sev) }} />
          {severityLabel[sev.toLowerCase()] || sev}
        </span>
      )
    },
  }),
  columnHelper.accessor('summary', {
    header: '发现',
    size: 392,
    cell: (ctx) => {
      const f = ctx.row.original
      return (
        // 摘要是这张表的主文本：一句话的结论。一行 363px 放不下（实测五十行都超），折两行再截，悬停给全文
        <span className="flex items-start gap-2 overflow-hidden">
          <span className="min-w-0 line-clamp-2 wrap-anywhere" title={f.summary}>
            {f.summary}
          </span>
          {f.triage_note && (
            <StickyNote
              role="img"
              className="mt-0.5 h-3.5 w-3.5 flex-shrink-0 text-text-tertiary"
              aria-label="有处置备注"
            >
              <title>有处置备注</title>
            </StickyNote>
          )}
        </span>
      )
    },
  }),
  columnHelper.accessor('class', {
    header: '类型',
    size: 120,
    cell: (ctx) => {
      const f = ctx.row.original
      return (
        <span
          className={cn('block truncate text-xs', f.class === 'other' ? 'text-text-tertiary' : 'text-text-secondary')}
          title={f.cwe ? `${f.class_name} · ${f.cwe}` : f.class_name}
        >
          {f.class_name}
        </span>
      )
    },
  }),
  columnHelper.display({
    id: 'location',
    header: '地址',
    size: 240,
    cell: (ctx) => {
      const location = findingLocation(ctx.row.original)
      return (
        <span
          className={cn('block truncate font-mono text-xs', location ? 'text-text-secondary' : 'text-text-tertiary')}
          title={location}
        >
          {location || '—'}
        </span>
      )
    },
  }),
  columnHelper.accessor('source', {
    header: '来源',
    size: 90,
    cell: (ctx) => {
      const source = ctx.getValue()
      return (
        <span className="text-xs" style={{ color: sourceColor(source) }}>
          {sourceLabel(source)}
        </span>
      )
    },
  }),
  columnHelper.accessor('status', {
    header: '状态',
    size: 96,
    cell: (ctx) => {
      const meta = findingStatusMeta(ctx.getValue())
      return (
        <span className="inline-flex items-center gap-1.5 text-xs" style={{ color: meta.color }}>
          <i aria-hidden className="h-1.5 w-1.5 rounded-full" style={{ background: meta.color }} />
          {meta.label}
        </span>
      )
    },
  }),
  columnHelper.display({
    id: 'expand',
    // 箭头只示意「整行可点开」：表头给读屏一个列名，图标本身不播报
    header: () => <span className="sr-only">详情</span>,
    size: 48,
    cell: () => <ChevronRight aria-hidden className="h-4 w-4 text-text-tertiary opacity-50" />,
  }),
]
