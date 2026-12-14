import { memo, type ReactNode } from 'react'
import type { LogEntry } from '@/api/types'
import { fullTime } from '@/lib/format'
import { cn } from '@/lib/utils'

// ── 展示辅助 ─────────────────────────────────────────────────────────────

// 级别徽标的底是语义色按 15% 混到 --surface 上的不透明色，而不是半透明叠色：行本身带底色
// （error 行的红底、悬停的 surface-2），半透明徽标会叠出更深的底，文字对比度跌破 4.5:1。
// 不透明底让徽标在任何行上都与它在 --surface 上一样（语义色 token 的对比度约束即以此为前提）。
const LEVEL_BADGE: Record<string, string> = {
  error: 'bg-[color-mix(in_oklab,var(--status-error)_15%,var(--surface))] text-status-error',
  warn: 'bg-[color-mix(in_oklab,var(--status-warning)_15%,var(--surface))] text-status-warning',
  warning: 'bg-[color-mix(in_oklab,var(--status-warning)_15%,var(--surface))] text-status-warning',
  info: 'bg-[color-mix(in_oklab,var(--status-info)_15%,var(--surface))] text-status-info',
  debug: 'bg-surface-3 text-text-tertiary',
}

function badgeClass(level: string): string {
  return LEVEL_BADGE[level] ?? 'bg-surface-3 text-text-tertiary'
}

function fmtTime(iso: string): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  const pad = (n: number, w = 2) => String(n).padStart(w, '0')
  const hms = `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}.${pad(d.getMilliseconds(), 3)}`
  const now = new Date()
  const sameDay =
    d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()
  return sameDay ? hms : `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${hms}`
}

/** pid@host → pid@短主机（行内紧凑展示；完整值走 title）。 */
export function shortInstance(instance: string): string {
  const at = instance.indexOf('@')
  if (at < 0) return instance
  return `${instance.slice(0, at)}@${instance.slice(at + 1).split('.')[0]}`
}

/** 行详情内容：消息全文 + error 值 + 日志文件（含副本）与进程实例、调用位置 + 业务扩展字段。 */
function rowDetail(e: LogEntry): Array<{ label: string; value: string; tone?: 'error' }> {
  const out: Array<{ label: string; value: string; tone?: 'error' }> = [
    { label: 'message', value: e.message },
  ]
  if (e.error) out.push({ label: 'error', value: e.error, tone: 'error' })
  out.push({ label: 'file', value: `${e.file}.log` })
  out.push({ label: 'instance', value: e.instance })
  if (e.caller) out.push({ label: 'caller', value: e.caller })
  for (const [k, v] of Object.entries(e.fields ?? {})) {
    out.push({ label: k, value: typeof v === 'string' ? v : JSON.stringify(v) })
  }
  return out
}

// ── 行内摘要合成 ─────────────────────────────────────────────────────────
// message 往往是结构化日志的占位符（"request"/"Connect"），信息量在字段里。
// 列表行按形状还原一行可读文本（业界日志查看器的通行做法），全量字段仍走展开。

const SUMMARY_MAX = 200

function summaryText(v: unknown): string {
  // JSON.stringify(undefined) 返回 undefined 值——空缺字段兜底为空串
  const s = typeof v === 'string' ? v : (JSON.stringify(v) ?? '')
  return s.length > SUMMARY_MAX ? s.slice(0, SUMMARY_MAX) + '…' : s
}

function entrySummary(e: LogEntry): string {
  const f = e.fields ?? {}
  // 1. HTTP 访问形状：方法 路径 状态 · 耗时 · 客户端
  if (typeof f.method === 'string' && typeof f.path === 'string') {
    const status = typeof f.status === 'number' ? ` ${f.status}` : ''
    const latency = typeof f.latency_ms === 'number' ? ` · ${f.latency_ms}ms` : ''
    const client = typeof f.client === 'string' ? ` · ${f.client}` : ''
    return `${f.method} ${f.path}${status}${latency}${client}`
  }
  // 2. 错误文本是一等公民：message 作为上下文前缀（"xxx failed: connect refused"）
  const errText = e.error || summaryText(f.err) || summaryText(f.error) || ''
  if (errText) {
    const cause = errText.replace(/\s+/g, ' ')
    return e.message && e.message !== cause ? `${e.message}: ${cause}` : cause
  }
  // 3. 其余业务字段 k=v 紧凑拼接
  const keys = Object.keys(f)
  if (keys.length > 0) {
    return keys.map((k) => `${k}=${summaryText(f[k])}`).join(' ')
  }
  return e.message
}

// ── 单行日志 ─────────────────────────────────────────────────────────────

/**
 * 日志行里的一列：内容后面跟一个屏幕上看不见的空格。各列在视觉上靠间距分开、文字里没有空白，
 * 没有它读屏会把相邻两列连着念（「info[runner」）。空格不占可见宽度，行高与布局不变。
 *
 * hiddenBelowSm：这一列本身在窄屏（< sm）下不显示。它后面的空格要跟着一起消失——可访问名是从
 * 内容生成的，窄屏下名字里不能有屏幕上看不见的东西。
 */
function Cell({
  children,
  className,
  title,
  hiddenBelowSm = false,
}: {
  children: ReactNode
  className?: string
  title?: string
  hiddenBelowSm?: boolean
}) {
  return (
    <>
      <span className={cn('shrink-0 text-text-tertiary', className)} title={title}>
        {children}
      </span>
      <span className={hiddenBelowSm ? 'sr-only max-sm:hidden' : 'sr-only'}> </span>
    </>
  )
}

// memo：3s 增量轮询会新建 byService Map 触发整表 diff，行内容未变的行靠
// 引用稳定（entry 对象只增不改 + 原始值 props）跳过重渲染。
export const LogRow = memo(function LogRow({
  e,
  open,
  onToggle,
}: {
  e: LogEntry
  open: boolean
  onToggle: (key: string) => void
}) {
  const key = `${e.file}:${e.offset}`
  const summary = entrySummary(e)
  return (
    <>
      <div
        role="button"
        tabIndex={0}
        aria-expanded={open}
        title="点击展开详情"
        onClick={() => onToggle(key)}
        onKeyDown={(ev) => {
          if (ev.key === 'Enter' || ev.key === ' ') {
            ev.preventDefault()
            onToggle(key)
          }
        }}
        className={cn(
          // 窄屏（< 640）摘要换到第二行：时间 + 级别 + 进程已占满一行宽，同行只剩零宽。
          'flex cursor-pointer flex-wrap items-baseline gap-x-2.5 whitespace-nowrap px-4 py-[3px] font-mono text-xs leading-relaxed sm:flex-nowrap',
          e.level === 'error' ? 'bg-status-error/6 hover:bg-status-error/10' : 'hover:bg-surface-2',
        )}
      >
        {/* 不写 aria-label：可访问名从内容生成，永远是屏幕上的文字本身（WCAG 2.5.3「标签包含于
            名称」——这条规则要求可见文字原样连续地出现在名字里，重新拼接、哪怕只是补空格都会
            对不上）。各列在视觉上靠间距分开、文字里没有空白，所以每列后面跟一个屏幕上看不见的
            空格（Cell），读屏才不会把「info[runner」连着念。完整的时间与实例只在悬停提示里、
            窄屏上的主机名还是短的，作为看不见的补充接在最后。 */}
        <Cell title={e.time}>{fmtTime(e.time)}</Cell>
        <Cell className={cn('w-11 shrink-0 rounded px-0 text-center text-2xs font-bold leading-5', badgeClass(e.level))}>
          {e.level}
        </Cell>
        <Cell title={e.instance}>
          [<span className="font-semibold text-accent">{e.service}</span>
          {/* 窄屏让位给消息摘要：实例与调用位置收进展开详情（详情始终含全量字段）。 */}
          <span className="hidden sm:inline">
            {' · '}
            <span className="text-text-tertiary">{shortInstance(e.instance)}</span>
          </span>
          ]
        </Cell>
        <Cell className="min-w-0 flex-1 basis-full truncate text-text sm:basis-auto" title={summary}>
          {summary}
        </Cell>
        {/* 调用位置只在宽屏显示；窄屏下它不在可见文字里，名字里也不该有（否则语音控制照着屏幕念不出来） */}
        {e.caller && (
          <Cell className="hidden shrink-0 text-2xs text-text-tertiary sm:inline" hiddenBelowSm>
            {e.caller}
          </Cell>
        )}
        <span className="sr-only">· {fullTime(e.time)} · {e.instance}</span>
      </div>
      {open && (
        <div
          className={cn(
            'mb-1.5 ml-[92px] mr-4 whitespace-pre-wrap break-all rounded-lg bg-surface-2 px-3 py-2 font-mono text-xs text-text-secondary',
            e.level === 'error' ? 'border-l-2 border-status-error' : 'border-l-2 border-border-strong',
          )}
        >
          {rowDetail(e).map(({ label, value, tone }) => (
            <div key={label} className={tone === 'error' ? 'text-status-error' : undefined}>
              {label}: {value}
            </div>
          ))}
        </div>
      )}
    </>
  )
})
