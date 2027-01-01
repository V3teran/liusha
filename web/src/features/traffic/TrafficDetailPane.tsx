import { X } from 'lucide-react'
import type { TrafficConsumer, TrafficDetail } from '@/api/types'
import { SECTION_TITLE_CLASS } from '@/components/ui/control'
import { fullTime, humanBytes } from '@/lib/format'
import { taskStatusMeta } from '@/lib/taskStatus'
import { cn } from '@/lib/utils'
import { JumpLinks } from '@/features/relations/TaskJumpLinks'
import { taskJumps } from '@/features/relations/taskJumps'
import { methodColor, statusColor } from './httpStatus'
import { RawMessageBlock } from './RawMessageBlock'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'

interface TrafficDetailPaneProps {
  detail: TrafficDetail | null
  loading: boolean
  error: string
  onRetry: () => void
  onClose: () => void // 关闭详情，列表恢复占满全高
}

// 消费本条流量的一个代理捕获任务：主机 + 状态，下面是这个任务的跳转（任务、对话、发现、
// 探索图）。发现属于任务——这里的「发现」是这个任务的成果，库里不记录发现来自哪条流量。
function ConsumerRow({ c }: { c: TrafficConsumer }) {
  const jumps = taskJumps(
    { taskId: c.task_id, conversationId: c.conversation_id, source: c.source, findingCount: c.finding_count, from: 'task' },
    ['task', 'conversation', 'findings', 'exploration'],
  )
  return (
    <li className="flex flex-col gap-2 rounded-lg border border-border-subtle bg-surface-2 px-3 py-2">
      <span className="flex min-w-0 items-center gap-2 text-xs">
        <span className="min-w-0 truncate text-text">{c.host}</span>
        {c.status && (
          <span
            className="inline-flex flex-shrink-0 items-center gap-1.5"
            style={{ color: taskStatusMeta(c.status).color }}
          >
            <span className="h-1.5 w-1.5 rounded-full" style={{ background: taskStatusMeta(c.status).color }} aria-hidden="true" />
            {taskStatusMeta(c.status).label}
          </span>
        )}
      </span>
      <JumpLinks jumps={jumps} />
    </li>
  )
}

// 流量详情面板：按需出现在列表下方，展示单条完整流量。仅在选中某行后由页面挂载。
// 顶部元信息行（#序号 · 方法 · 状态 · URL · 时间 + 关闭按钮）让详情区自明「我在看哪条」——
// 翻页/换筛选后选中行不在本页时（孤儿报文场景）仍可辨认，列表滚动后选中行滚出视口同理。
// 其下为消费任务列表（M:N，空则隐藏；每个任务带它的跳转）；再下为请求/响应两块整条报文文本（各自带 原文/美化 切换）。
export function TrafficDetailPane({ detail, loading, error, onRetry, onClose }: TrafficDetailPaneProps) {
  const closeButton = (
    <button
      type="button"
      onClick={onClose}
      aria-label="关闭详情"
      className="inline-flex h-8 w-8 flex-shrink-0 items-center justify-center rounded-md text-text-tertiary transition-colors hover:bg-surface-2 hover:text-text"
    >
      <X aria-hidden className="h-4 w-4" />
    </button>
  )
  if (loading || error) {
    return (
      <div className="flex h-full min-h-0 flex-col">
        <div className="flex shrink-0 items-center justify-between border-b border-border px-4 py-2">
          <h2 className={SECTION_TITLE_CLASS}>流量详情</h2>
          {closeButton}
        </div>
        <div className="min-h-0 flex-1 overflow-y-auto" tabIndex={0}>
          {loading ? <LoadingState className="py-6" /> : <ErrorState message={error} onRetry={onRetry} className="py-6" />}
        </div>
      </div>
    )
  }
  if (!detail) return null

  // 边界防御：consumed_by 来自外部 API，形状不可信（旧后端/异常响应可能缺字段）。
  const consumers = detail.consumed_by ?? []
  const truncation = truncationNote(detail.request_body_truncated_at, detail.response_body_truncated_at)

  return (
    <div className="flex h-full min-h-0 flex-col">
      {/* 元信息行：详情区自明条目身份（孤儿报文场景下仍可辨认）；关闭按钮同行右对齐，Esc 亦可关闭。
          方法与状态码和列表同一写法（方法着色，状态码按结果着色）。 */}
      <div className="flex flex-shrink-0 items-center gap-2 border-b border-border px-4 py-2">
        <span className="flex-shrink-0 text-xs tabular-nums text-text-tertiary">#{detail.id}</span>
        <span className="flex-shrink-0 text-xs font-medium" style={{ color: methodColor(detail.method) }}>
          {detail.method}
        </span>
        <span
          className="flex-shrink-0 text-sm font-medium tabular-nums"
          style={{ color: statusColor(detail.status_code) }}
        >
          {detail.status_code || '—'}
        </span>
        <span className="min-w-0 flex-1 truncate font-mono text-xs text-text" title={detail.url || detail.path}>
          {detail.url || detail.path || '—'}
        </span>
        {/* 手机宽度藏起完整时刻（网址的悬停提示里仍有）：这一行不折行，先保住网址的可读宽度 */}
        <span className="hidden flex-shrink-0 text-xs tabular-nums text-text-secondary sm:inline" title={fullTime(detail.captured_at)}>
          {fullTime(detail.captured_at)}
        </span>
        {closeButton}
      </div>

      <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto px-4 pb-4 pt-1">
        {consumers.length > 0 && (
          <section>
            <h2 className={cn(SECTION_TITLE_CLASS, 'mb-2')}>消费任务</h2>
            <ul className="flex flex-col gap-2">
              {consumers.map((c) => (
                <ConsumerRow key={c.task_id} c={c} />
              ))}
            </ul>
          </section>
        )}

        {truncation && (
          <p role="note" className="rounded-md border border-status-warning/40 px-3 py-2 text-xs text-status-warning">
            {truncation}
          </p>
        )}

        {/* 请求/响应：默认左右并排便于对照；仅极窄屏（<md）纵向堆叠避免字段截断。 */}
        <div className="grid min-w-0 gap-4 md:grid-cols-2">
          <RawMessageBlock title="请求" raw={detail.request_raw} emptyHint="无请求报文" />
          <RawMessageBlock title="响应" raw={detail.response_raw} emptyHint="无响应报文" />
        </div>
      </div>
    </div>
  )
}

/**
 * 消息体被采集上限截断时的说明：截断后的报文看上去仍是完整的，不写明的话会把开头当成全部。
 * 都没截断（或旧后端没给）时为空。
 */
function truncationNote(reqCut?: number, respCut?: number): string {
  const parts: string[] = []
  if (reqCut) parts.push(`请求体只采集了前 ${humanBytes(reqCut)}`)
  if (respCut) parts.push(`响应体只采集了前 ${humanBytes(respCut)}`)
  return parts.length ? `${parts.join('，')}，之后的内容没有采集。` : ''
}
