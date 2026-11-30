import { flexRender, getCoreRowModel, useReactTable, type ColumnDef, type TableMeta, type VisibilityState } from '@tanstack/react-table'
import { cn } from '@/lib/utils'
import { columnPixelWidths, totalColumnWidth } from '@/lib/tableLayout'
import { EmptyState } from '@/components/ui/EmptyState'

const SKELETON_ROWS = 8

interface DataTableProps<T> {
  rows: T[]
  columns: ColumnDef<T, any>[]
  /** 单元格水平内边距（px-3 / px-4，表头同步） */
  cellPadding?: 'px-3' | 'px-4'
  loading: boolean
  /** 有生效的搜索 / 筛选：空结果显示「没有匹配的X」，否则显示「暂无X」 */
  hasFilter?: boolean
  /** 空态名词（任务、发现……） */
  emptyNoun: string
  /** 无数据时的说明：数据从哪来、怎么产生 */
  emptyHint: string
  /** 行数据错误标记（如 HTTP 5xx 流量行整行红染） */
  rowError?: (row: T) => boolean
  /** 行级内联样式（如发现行把严重度色挂到 --sev 变量驱动左边条悬停） */
  rowStyle?: (row: T) => React.CSSProperties | undefined
  /** 行 className 追加（如保存中降透明度） */
  rowClassName?: (row: T) => string | undefined
  /** 选中态（行 aria-selected + inset 描边；不传则行无选中语义） */
  selectedId?: string | number | null
  /** 行主键（默认 row.id；getRowId 同源） */
  getRowId?: (row: T) => string
  /** 行可点击（点击/键盘 Enter/Space 触发），不传则行不可点 */
  onRowClick?: (row: T) => void
  /** 行 aria-label（无障碍；onRowClick 存在时建议提供） */
  rowAriaLabel?: (row: T) => string
  /** react-table meta（列工厂内 ctx.table.options.meta 消费，如 # 序号列 startIndex） */
  meta?: TableMeta<T>
  /** 表头 sticky（长列表滚动时列头常驻） */
  stickyHeader?: boolean
  /** 表格无障碍名（可点击行时表格以具名 grid 暴露） */
  ariaLabel?: string
  /** 列可见性（列 id → false 即隐藏）：列宽与最小宽度只按显示着的列计算 */
  columnVisibility?: VisibilityState
}

/**
 * react-table 通用外壳：table-fixed + colgroup 设计像素列宽（columnDef.size 单点
 * 定义——窄容器锁像素出真实横向滚动，宽容器按权重等比拉伸，见 tableLayout）+
 * 骨架屏/空态/行点击与键盘可达/选中态描边。任务 / 流量 / 模型调用 / 发现等列表共用。
 */
export function DataTable<T>({ rows, columns, cellPadding = 'px-4', loading, hasFilter, emptyNoun, emptyHint, rowError, selectedId, getRowId, onRowClick, rowAriaLabel, rowStyle, rowClassName, meta, stickyHeader, ariaLabel, columnVisibility }: DataTableProps<T>) {
  const table = useReactTable({
    data: rows,
    columns,
    getCoreRowModel: getCoreRowModel(),
    getRowId: getRowId ?? ((row: T) => String((row as { id?: unknown }).id ?? '')),
    meta,
    state: { columnVisibility: columnVisibility ?? {} },
  })
  const leafColumns = table.getVisibleLeafColumns()
  const sizes = leafColumns.map((col) => col.columnDef.size ?? 1)
  const colWidths = columnPixelWidths(sizes)
  const minWidth = totalColumnWidth(sizes)
  const colCount = leafColumns.length
  const cellCls = `overflow-hidden ${cellPadding} py-2`
  const isEmpty = !loading && rows.length === 0

  return (
    <div className="overflow-hidden rounded-xl border border-border bg-surface shadow-sm">
    {/* 窄屏下表格按设计列宽横向滚动：滚动容器本身可聚焦，键盘用户也能左右滚（空表时没有别的可聚焦元素） */}
    <div role="region" aria-label={ariaLabel ?? `${emptyNoun}列表`} tabIndex={0} className="overflow-x-auto">
      {/* 可选行表格走 WAI-ARIA grid 模式：表格为 grid、行保持原生 row 语义——选中态
          aria-selected 在 row 上合法，单元格内可放交互控件（复制按钮等）。 */}
      <table
        role={onRowClick ? 'grid' : undefined}
        aria-label={ariaLabel}
        className="w-full border-collapse table-fixed"
        style={{ minWidth }}
      >
        <colgroup>
          {leafColumns.map((col, i) => (
            <col key={col.id} style={{ width: colWidths[i] }} />
          ))}
        </colgroup>
        <thead className={cn(stickyHeader && 'sticky top-0 z-10 bg-surface')}>
          {table.getHeaderGroups().map((hg) => (
            <tr key={hg.id} className="border-b border-border">
              {hg.headers.map((h) => (
                <th
                  key={h.id}
                  // 列定义声明的悬停解释（meta.headerTitle）：此前声明了却没人渲染，模型调用「响应耗时」的提示一直是死的
                  title={h.column.columnDef.meta?.headerTitle}
                  className={cn(
                    // relative：表头里的 sr-only 列名（绝对定位）以单元格为参照、随表格滚动容器裁剪，
                    // 否则它按页面定位，落在宽表格最右侧的位置把整页撑出横向滚动。
                    `relative ${cellPadding} py-2 text-left text-xs font-semibold uppercase tracking-wide text-text-tertiary`,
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
                  <td key={c} className={cellCls}>
                    <span className="block h-2.5 animate-pulse rounded bg-surface-2" />
                  </td>
                ))}
              </tr>
            ))
          ) : isEmpty ? null : (
            table.getRowModel().rows.map((row) => {
              const v = row.original
              const clickable = !!onRowClick
              const selected = clickable && selectedId != null && row.id === String(selectedId)
              return (
                <tr
                  key={row.id}
                  tabIndex={clickable ? 0 : undefined}
                  aria-label={rowAriaLabel?.(v)}
                  aria-selected={clickable ? selected : undefined}
                  onClick={clickable ? () => onRowClick(v) : undefined}
                  onKeyDown={
                    clickable
                      ? (e) => {
                          // 只在行本身拿着焦点时接手：行内控件（操作按钮等）冒泡上来的按键归它们自己
                          if (e.target !== e.currentTarget) return
                          if (e.key === 'Enter' || e.key === ' ') {
                            e.preventDefault()
                            onRowClick(v)
                          }
                        }
                      : undefined
                  }
                  style={rowStyle?.(v)}
                  data-error={rowError?.(v)}
                  className={cn(
                    'border-b border-border text-sm transition-colors last:border-b-0',
                    clickable && 'cursor-pointer hover:bg-surface-2',
                    clickable && selected && 'bg-accent/12 shadow-[inset_2px_0_0_var(--accent)]',
                    // 错误行带红底：三级文字色只对 --surface 保证 4.5:1，在红底上提升为二级文字色。
                    rowError?.(v) &&
                      'bg-status-error/[0.08] hover:bg-status-error/[0.14] [&_.text-text-tertiary]:text-text-secondary',
                    rowClassName?.(v),
                  )}
                >
                  {row.getVisibleCells().map((cell) => (
                    // 表头与单元格按同一份声明（meta.align）对齐：全站列表同一个规则——数值列靠右
                    // （按位比大小），文本、时间、徽章列靠左。列定义里不再各写一遍，写了两处就会错位。
                    // relative 与表头同理：单元格里的 sr-only 文字是绝对定位的，不以单元格为参照就会按页面
                    // 定位、逃出横向滚动区，把整页撑出横向滚动。
                    <td
                      key={cell.id}
                      className={cn(
                        'relative',
                        cellCls,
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
        <EmptyState kind="no-match" noun={emptyNoun} />
      ) : (
        <EmptyState kind="empty" noun={emptyNoun} hint={emptyHint} />
      ))}
    </div>
  )
}
