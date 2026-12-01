import { useMemo } from 'react'
import { flexRender, getCoreRowModel, useReactTable } from '@tanstack/react-table'
import { columnPixelWidths, totalColumnWidth } from '@/lib/tableLayout'
import { cn } from '@/lib/utils'
import { EmptyState } from '@/components/ui/EmptyState'
import type { CredentialRow } from './useCredentialQueries'
import type { CredentialTableMeta } from './credentialColumns'
import { buildCredentialColumns } from './credentialColumns'

interface CredentialTableProps {
  rows: CredentialRow[]
  loading: boolean
  hasFilter: boolean
  selectedRowId: string | null
  meta: CredentialTableMeta
  onRowClick: (row: CredentialRow) => void
}

const SKELETON_ROWS = 8

// 密集凭证表：真实 <table> 语义（对齐流量表的模式）——列宽由列工厂单点定义，
// table-fixed + colgroup 百分比宽度随容器等比缩放。行点击右侧滑出详情面板。
export function CredentialTable({
  rows,
  loading,
  hasFilter,
  selectedRowId,
  meta,
  onRowClick,
}: CredentialTableProps) {
  // 列定义稳定化 + 不设 getRowId：v8.21.3 下「每渲染新建列数组」或
  // 「getRowId + 整体替换 data」都会让核心行模型缓存陈旧——实测 data
  // 已更新为 1 行、tbody 仍渲染替换前的 2 行。选中态在父层按原始数据
  // 比对（不依赖 row.id），索引 id 对本表无损失。
  const columns = useMemo(() => buildCredentialColumns(), [])
  const table = useReactTable({
    data: rows,
    columns,
    getCoreRowModel: getCoreRowModel(),
    meta,
  })
  const leafColumns = table.getAllLeafColumns()
  const sizes = leafColumns.map((col) => col.columnDef.size ?? 1)
  const colWidths = columnPixelWidths(sizes)
  const minWidth = totalColumnWidth(sizes)
  const colCount = leafColumns.length
  const isEmpty = !loading && rows.length === 0

  return (
    <div className="overflow-hidden rounded-xl border border-border bg-surface shadow-sm">
    {/* 窄屏下表格横向滚动：滚动容器本身可聚焦，键盘用户也能左右滚（空表时没有别的可聚焦元素） */}
    <div role="region" aria-label="凭证列表" tabIndex={0} className="overflow-x-auto">
      {/* min-width 兜底：窄屏出横向滚动条，列不压缩（全站表格统一约定） */}
      <table role="grid" aria-label="凭证列表" className="w-full border-collapse table-fixed" style={{ minWidth }}>
        <colgroup>
          {leafColumns.map((col, i) => (
            <col key={col.id} style={{ width: colWidths[i] }} />
          ))}
        </colgroup>
        <thead>
          {table.getHeaderGroups().map((hg) => (
            <tr key={hg.id} className="border-b border-border">
              {hg.headers.map((h) => (
                <th
                  key={h.id}
                  className={cn(
                    'px-4 py-2 text-left text-xs font-semibold uppercase tracking-wide text-text-tertiary',
                    h.column.columnDef.meta?.align === 'right' && 'text-right',
                  )}
                >
                  {flexRender(h.column.columnDef.header, h.getContext())}
                </th>
              ))}
            </tr>
          ))}
        </thead>
        <tbody>
          {loading && rows.length === 0 ? (
            Array.from({ length: SKELETON_ROWS }).map((_, i) => (
              <tr key={i} className="border-b border-border last:border-b-0">
                {Array.from({ length: colCount }).map((_, c) => (
                  <td key={c} className="px-4 py-2">
                    <span className="block h-2.5 animate-pulse rounded bg-surface-2" />
                  </td>
                ))}
              </tr>
            ))
          ) : isEmpty ? null : (
            table.getRowModel().rows.map((row) => {
              const v = row.original
              const selected = v.rowId === selectedRowId
              return (
                <tr
                  key={row.id}
                  tabIndex={0}
                  aria-label={`查看用户名 ${v.identity.username} 的凭证`}
                  aria-selected={selected}
                  onClick={() => onRowClick(v)}
                  onKeyDown={(e) => {
                    // 只在行本身拿着焦点时接手：行内的编辑框与删除按钮冒泡上来的按键归它们自己
                    if (e.target !== e.currentTarget) return
                    if (e.key === 'Enter' || e.key === ' ') {
                      e.preventDefault()
                      onRowClick(v)
                    }
                  }}
                  className="cursor-pointer border-b border-border text-sm transition-colors last:border-b-0 hover:bg-surface-2 aria-selected:!bg-accent/12 aria-selected:shadow-[inset_2px_0_0_var(--accent)]"
                >
                  {row.getVisibleCells().map((cell) => (
                    // 表头与单元格按同一份声明（meta.align）对齐，与 DataTable 同一个规则；relative 的理由见那里
                    <td
                      key={cell.id}
                      className={cn(
                        'relative overflow-hidden px-4 py-2',
                        cell.column.columnDef.meta?.align === 'right' && 'text-right',
                      )}
                    >
                      {flexRender(cell.column.columnDef.cell, cell.getContext())}
                    </td>
                  ))}
                </tr>
              )
            })
          )}
        </tbody>
      </table>
    </div>
    {/* 空态放在横向滚动区外：放进表格会按设计列宽居中，窄屏下落到可视区之外 */}
    {isEmpty &&
      (hasFilter ? (
        <EmptyState kind="no-match" scope="search" noun="凭证" />
      ) : (
        <EmptyState kind="empty" noun="凭证" hint="点击「录入」手动添加，或由任务运行时自动写入。" />
      ))}
    </div>
  )
}
