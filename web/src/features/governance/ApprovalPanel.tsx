import { useState } from 'react'
import { Link } from 'react-router-dom'
import { errorText } from '@/api/client'
import { actorLabel, type ApprovalItem, type ApprovalStatus } from '@/api/governance'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { FormDialog } from '@/components/ui/FormDialog'
import { TEXTAREA_CLASS } from '@/components/ui/control'
import { toast } from '@/components/ui/toast'
import { shortDateTime } from '@/lib/format'
import { conversationPath } from '@/lib/source'
import { cn } from '@/lib/utils'
import { useDecideApproval } from './useGovernanceQueries'

// 一次审批的展示与决定：规则、审的东西（执行前的一次调用，或假设的复现配方）、理由与状态；
// 待批准的可以批准（批注可空）或驳回（理由必填）。收件箱、对话时间线与探索图详情共用。

const APPROVAL_STATUS: Record<ApprovalStatus, { label: string; color: string }> = {
  pending: { label: '待批准', color: 'var(--status-warning)' },
  approved: { label: '已批准', color: 'var(--status-success)' },
  rejected: { label: '已驳回', color: 'var(--status-error)' },
  withdrawn: { label: '已收回', color: 'var(--status-neutral)' },
}

/** 审的东西：执行前的一次调用，或假设的复现配方。 */
const SUBJECT_LABEL = { action: '执行前申请', claim: '假设的复现配方' } as const

/** 要人批准 = 待批准且任务进行中（任务结束后挂着的申请不再需要人处理）。 */
export function isActionable(a: ApprovalItem): boolean {
  return a.status === 'pending' && a.task_active
}

function pretty(v: unknown): string {
  try {
    return JSON.stringify(v, null, 2)
  } catch {
    return String(v)
  }
}

/** 决定的记录：谁批准或驳回、何时、批注或理由。收回没有决定人，只写收回的时刻。 */
function decisionLine(a: ApprovalItem): string {
  if (a.status === 'withdrawn') return a.decided_at ? `已收回 · ${shortDateTime(a.decided_at)}` : '已收回'
  const head = `${actorLabel(a.decided_by)} ${a.status === 'approved' ? '批准' : '驳回'}`
  const at = a.decided_at ? `于 ${shortDateTime(a.decided_at)}` : ''
  return [head + at, a.note].filter(Boolean).join('：')
}

export function ApprovalPanel({
  approval: a,
  showTask = false,
  className,
}: {
  approval: ApprovalItem
  /** 收件箱跨任务列出：带上所属任务与对话入口。 */
  showTask?: boolean
  className?: string
}) {
  const status = a.status === 'pending' && !a.task_active ? APPROVAL_STATUS.withdrawn : APPROVAL_STATUS[a.status]
  return (
    <div className={cn('flex flex-col gap-2 text-sm', className)}>
      <div className="flex flex-wrap items-center gap-2">
        <Badge size="sm" color={status.color}>
          {a.status === 'pending' && !a.task_active ? '任务已结束' : status.label}
        </Badge>
        <span className="font-medium text-text">
          {a.rule_code}「{a.rule_name}」
        </span>
        <span className="text-xs text-text-tertiary">
          {SUBJECT_LABEL[a.subject]}
          {a.requested_by === 'evaluator' ? ' · 评估者复现前补上' : ''}
        </span>
        <span className="ml-auto text-xs text-text-tertiary">{shortDateTime(a.created_at)}</span>
      </div>
      <p className="text-xs text-text-secondary">规则：{a.rule_condition}</p>
      {showTask && (
        <p className="truncate text-xs text-text-secondary" title={a.task_goal}>
          任务：
          {a.conversation_id ? (
            <Link className="text-text underline-offset-2 hover:underline" to={conversationPath(a.task_source, a.conversation_id)}>
              {a.task_goal}
            </Link>
          ) : (
            a.task_goal
          )}
        </p>
      )}
      {a.subject === 'action' && a.instruction && <p className="text-xs text-text-secondary">动作：{a.instruction}</p>}
      {a.subject === 'claim' && a.statement && <p className="text-xs text-text-secondary">主张：{a.statement}</p>}
      <div>
        <p className="mb-1 text-xs font-medium text-text-secondary">
          {a.subject === 'action' ? `要执行的调用：${a.call?.tool ?? ''}` : '复现配方（验证时按它执行其中的操作，可能不止一次）'}
        </p>
        <pre tabIndex={0} className="max-h-64 overflow-auto rounded-md border border-border bg-surface-2 px-3 py-2 font-mono text-xs text-text">
          {pretty(a.subject === 'action' ? a.call?.arguments : a.recipe)}
        </pre>
      </div>
      <p className="whitespace-pre-wrap text-sm text-text">理由：{a.reason}</p>
      {a.status !== 'pending' && (a.note || a.decided_by || a.status === 'withdrawn') && (
        <p className="whitespace-pre-wrap text-xs text-text-secondary">{decisionLine(a)}</p>
      )}
      {isActionable(a) && <DecisionButtons approval={a} />}
    </div>
  )
}

/** 批准（批注可空）与驳回（理由必填）。 */
function DecisionButtons({ approval: a }: { approval: ApprovalItem }) {
  const decide = useDecideApproval()
  const [open, setOpen] = useState<'approve' | 'reject' | null>(null)
  const [note, setNote] = useState('')
  // 关掉弹层即放弃写了一半的批注：驳回写的理由不能留到下一次批准里当批注提交
  const close = () => {
    setOpen(null)
    setNote('')
    decide.reset()
  }
  const submit = () => {
    if (!open) return
    decide.mutate(
      { id: a.id, decision: open, note: note.trim() },
      {
        onSuccess: () => {
          close()
          toast.success(open === 'approve' ? '已批准' : '已驳回')
        },
      },
    )
  }
  const rejecting = open === 'reject'
  return (
    <div className="flex justify-end gap-2">
      <Button size="sm" variant="ghost" onClick={() => setOpen('reject')}>
        驳回
      </Button>
      <Button size="sm" onClick={() => setOpen('approve')}>
        批准
      </Button>
      <FormDialog
        open={open !== null}
        onOpenChange={(next) => !next && close()}
        title={rejecting ? `驳回 ${a.rule_code}「${a.rule_name}」` : `批准 ${a.rule_code}「${a.rule_name}」`}
        description={
          rejecting
            ? a.subject === 'action'
              ? '这一次调用不会执行。理由交还执行者，它跳过这一步、做完动作的其余部分；规划者也会看到，不再安排等效的操作。'
              : '这条假设不做复现，标为「无定论」；理由交给规划者，它不会按原方向重提。'
            : a.subject === 'action'
              ? '系统会按申请原样执行这一次调用，结果与批注交还执行者，从断点继续。'
              : '假设进入验证：复现会按配方执行其中的操作，可能不止一次；配方之外的同类操作不做。'
        }
        submitLabel={rejecting ? '确认驳回' : '确认批准'}
        danger={rejecting}
        canSubmit={!rejecting || note.trim() !== ''}
        pending={decide.isPending}
        error={decide.error ? errorText(decide.error, rejecting ? '驳回失败' : '批准失败') : undefined}
        onSubmit={submit}
      >
        <label className="flex flex-col gap-1.5 text-xs font-medium text-text-secondary">
          {rejecting ? '驳回理由（必填）' : '批注（可空，交给执行者）'}
          <textarea
            className={TEXTAREA_CLASS}
            rows={3}
            value={note}
            maxLength={1000}
            onChange={(e) => setNote(e.target.value)}
            placeholder={rejecting ? '为什么不允许，执行者与规划者据此换一种做法' : '例如：只改这一条，不要动其他数据'}
          />
        </label>
      </FormDialog>
    </div>
  )
}
