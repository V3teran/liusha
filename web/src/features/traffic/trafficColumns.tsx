import { createColumnHelper } from '@tanstack/react-table'
import type { TrafficSummary } from '@/api/types'
import { CopyButton } from '@/components/CopyButton'
import { useCopyToClipboard } from '@/hooks/useCopyToClipboard'
import { clockTime, dateOnly, fullTime, humanBytes } from '@/lib/format'
import { HOST_COLUMN_SIZE } from '@/lib/tableLayout'
import { methodColor, statusColor } from './httpStatus'

const columnHelper = createColumnHelper<TrafficSummary>()

// # 抓包序号列：直显 bigserial id（单调、跨分页稳定、可引用）。
// 紧凑右对齐、等宽数字，不喧宾夺主。
// 数值列统一「表头与值同靠右」（tabular-nums 按位对齐便于比大小）；文本列同靠左。
const seqCol = columnHelper.accessor('id', {
  header: '#',
  size: 68,
  meta: { align: 'right' },
  cell: (ctx) => (
    <span className="block text-xs tabular-nums text-text-tertiary">{ctx.getValue()}</span>
  ),
})

// CopyableCell：长文本单元格通用形态——不换行、溢出省略号、hover title 展示全文，
// 尾随一个紧凑复制按钮（悬停显现原语：悬停或聚焦时显形，触屏常显）。host/url 两列共用。
function CopyableCell({ value }: { value: string }) {
  const { copiedKey, copy } = useCopyToClipboard()
  const text = value || '—'
  return (
    <span className="hover-reveal-scope flex items-center gap-1">
      <span className="min-w-0 flex-1 truncate font-mono text-sm text-text" title={value || undefined}>
        {text}
      </span>
      {value && (
        <CopyButton
          copied={copiedKey === 'cell'}
          onClick={() => copy('cell', value)}
          className="hover-reveal flex-shrink-0"
        />
      )}
    </span>
  )
}

const timeCol = columnHelper.accessor('captured_at', {
  header: '时间',
  size: 104,
  cell: (ctx) => {
    const iso = ctx.getValue()
    return (
      <span className="flex flex-col gap-px whitespace-nowrap text-xs tabular-nums text-text" title={fullTime(iso)}>
        <span>{dateOnly(iso) || '—'}</span>
        <span className="block text-xs text-text-tertiary">{clockTime(iso)}</span>
      </span>
    )
  },
})

const methodCol = columnHelper.accessor('method', {
  header: '方法',
  size: 94,
  cell: (ctx) => {
    const m = ctx.getValue()
    return (
      <span className="text-xs font-medium" style={{ color: methodColor(m) }}>
        {m || '—'}
      </span>
    )
  },
})

const statusCol = columnHelper.accessor('status_code', {
  header: '状态',
  size: 68,
  cell: (ctx) => {
    const code = ctx.getValue()
    return (
      <span className="text-sm font-medium tabular-nums" style={{ color: statusColor(code) }}>
        {code || '—'}
      </span>
    )
  },
})

const hostCol = columnHelper.accessor('host', {
  header: '主机',
  size: HOST_COLUMN_SIZE,
  cell: (ctx) => <CopyableCell value={ctx.getValue()} />,
})

const urlCol = columnHelper.accessor('url', {
  header: 'URL',
  size: 300, // 权重最大——占比例布局里的剩余大头
  // url 缺省时退化显示 path（旧数据/未抽取到完整 URL 的兜底），复制取实际展示值。
  cell: (ctx) => <CopyableCell value={ctx.getValue() || ctx.row.original.path} />,
})

const contentTypeCol = columnHelper.accessor('content_type', {
  header: '类型',
  // 164：最常见的「application/json」「text/event-stream」（16 字符，text-xs 等宽实测 122px）加单元格内边距放得下。
  // 132 时它们在 1440 宽下截成「application/j…」——被截掉的恰是说明类型的那一半。加宽后全表设计宽度合计 1126
  //（DESKTOP_TABLE_BUDGET）；更长的类型（application/javascript）仍截断，悬停给全文。
  size: 164,
  cell: (ctx) => {
    const ct = ctx.getValue()
    return (
      <span className="block truncate font-mono text-xs text-text-secondary" title={ct || undefined}>
        {ct || '—'}
      </span>
    )
  },
})

const lengthCol = columnHelper.accessor('resp_len', {
  header: '长度',
  size: 80,
  meta: { align: 'right' },
  cell: (ctx) => (
    <span className="block text-sm tabular-nums text-text-secondary">{humanBytes(ctx.getValue())}</span>
  ),
})

// 列宽为设计像素宽度（经 columnPixelWidths 渲染，窄容器锁像素、宽容器按权重拉伸）——对齐 modelCallColumns 模式，
// 列头/骨架/数据行不再各自维护一份 grid 字符串。
//
// showHost：仅当列表出现多个 host 时才显示 host 列（单 host 时每行重复同值是噪声，
// 与 ModelCallsPage 的 showProvider 同理）；host 排在 URL 前，符合「主机→URL」阅读顺序。
export function buildTrafficColumns(showHost: boolean) {
  return showHost
    ? [seqCol, timeCol, methodCol, statusCol, hostCol, urlCol, contentTypeCol, lengthCol]
    : [seqCol, timeCol, methodCol, statusCol, urlCol, contentTypeCol, lengthCol]
}
