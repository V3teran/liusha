import { CheckCircle2, XCircle, Rocket, Square, PauseCircle, PlayCircle, type LucideIcon } from 'lucide-react'
import type { TimelineEventMeta } from '@/api/types'
import { EndingHistory } from '@/features/tasks/EndingHistory'
import { endingLabel } from '@/lib/taskEnding'

interface TaskStatusCardProps {
  md: TimelineEventMeta
}

// 任务状态节点的呈现形状：图标 + 主文案 + 强调色（系统事件，非 agent 产出）。
interface StatusShape {
  icon: LucideIcon
  label: string
  color: string // 文案与图标色
}

function statusShape(md: TimelineEventMeta): StatusShape {
  switch (md.status) {
    case 'dispatched':
      return { icon: Rocket, label: '任务已下发', color: 'var(--color-accent)' }
    // 下发与开始是两件事：中间隔着排队，真正开始执行时才落下这一个
    case 'started':
      return { icon: PlayCircle, label: '任务已开始', color: 'var(--color-success)' }
    case 'completed':
      return { icon: CheckCircle2, label: '任务完成', color: 'var(--status-info)' }
    case 'aborted':
      // 「停止」只说人停下的；超时、中断次数达上限是系统中止的（与任务状态「已中止」同一个词）
      return { icon: Square, label: md.ending === 'stopped' ? '任务已停止' : '任务已中止', color: 'var(--status-neutral)' }
    case 'failed':
      return { icon: XCircle, label: '任务执行失败', color: 'var(--color-status-error)' }
    case 'paused':
      return { icon: PauseCircle, label: '任务已暂停', color: 'var(--status-neutral)' }
    case 'resumed':
      return { icon: PlayCircle, label: '任务已继续', color: 'var(--color-accent)' }
    default:
      return { icon: Square, label: md.status, color: 'var(--status-neutral)' }
  }
}

// 任务结束原因（ending，与任务行记下的同一组取值）写出来，标签与任务详情同一张表（lib/taskEnding）——
// 不写的话规划收敛与动作预算用尽在时间线上一模一样。人停止的不另写（标签「任务已停止」已经说了），
// 执行出错与中断次数达上限的由原因说明（reason）承担。
const ENDINGS_WITHOUT_LABEL = new Set(['stopped', 'failed', 'retries'])

// 报告字段行：completed/aborted 携轮数、发现数、结束原因与遗留数，failed 携 reason。
// 不认识的结束原因原样展示，宁多一字不瞒一况。遗留是结束时还没交代的事——
// 停下来不等于做完了，「任务完成」后面要看得见还剩几件（清单见当次结束记录）。
function reportFields(md: TimelineEventMeta): string[] {
  const parts: string[] = []
  if (md.rounds && md.rounds > 0) parts.push(`${md.rounds} 轮`)
  if (md.findings !== undefined && md.findings > 0) parts.push(`${md.findings} 个发现`)
  if (md.ending && !ENDINGS_WITHOUT_LABEL.has(md.ending)) parts.push(endingLabel(md.ending))
  if (['completed', 'aborted', 'failed'].includes(md.status)) {
    const remaining = md.outstanding
    parts.push(remaining == null || !Number.isInteger(remaining) || remaining < 0
      ? '未结事项未记录' : remaining === 0 ? '无未结事项' : `遗留 ${remaining} 件`)
    const count = md.disputed_count
    const hasCount = count != null && Number.isInteger(count) && count >= 0
    if (hasCount) {
      parts.push(count ? `${count} 项关闭有异议` : '无关闭异议')
    } else {
      parts.push(md.wrap_up_objection == null ? '异议情况未记录' : '关闭异议未记录')
    }
    if (md.ending === 'converged') {
      if (md.wrap_up_objection) parts.push('监察者不同意收尾')
      else if (hasCount && md.wrap_up_objection == null) parts.push('收尾意见未记录')
    }
  }
  if (md.reason) parts.push(md.reason)
  return parts
}

// TaskStatusCard 是任务生命周期节点（kind=task_status）：下发/开始/完成/停止/失败的时间线边界。
// 系统事件居中窄条呈现，与智能体卡（左侧带头像）、人的指令（右侧）形态区分——一眼分辨「谁在说话」
// 与「系统判定」。与运行中引导的回执同一种窄条（圆角、底色、边框一样）：失败原因可能折成几行，
// 胶囊形折行后两端会鼓成半圆。
export function TaskStatusCard({ md }: TaskStatusCardProps) {
  const shape = statusShape(md)
  const fields = reportFields(md)
  const Icon = shape.icon
  return (
    <div className="flex justify-center py-1.5" data-card="task-status">
      <div
        className="inline-flex max-w-[85%] flex-wrap items-center justify-center gap-x-2 gap-y-0.5 rounded-xl border border-border bg-surface-2 px-4 py-1.5 text-xs"
        role="status"
      >
        <span className="inline-flex items-center gap-1.5 font-medium" style={{ color: shape.color }}>
          <Icon className="h-3.5 w-3.5" aria-hidden />
          {shape.label}
        </span>
        {fields.length > 0 && (
          <span className="inline-flex min-w-0 flex-wrap wrap-anywhere text-text-secondary">
            {fields.map((p, i) => (
              <span key={i}>
                {i > 0 && ' · '}
                <span>{p}</span>
              </span>
            ))}
          </span>
        )}
        {md.task_id && md.ending_id && (
          <EndingHistory key={md.ending_id} taskId={md.task_id} endingId={md.ending_id} />
        )}
      </div>
    </div>
  )
}
