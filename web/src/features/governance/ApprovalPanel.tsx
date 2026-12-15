import { useState } from 'react'
import { Link } from 'react-router-dom'
import { errorText } from '@/api/client'
import { actorLabel, type ApprovalItem, type ApprovalStatus, type Operation } from '@/api/governance'
import { Button } from '@/components/ui/Button'
import { FormDialog } from '@/components/ui/FormDialog'
import { FIELD_LABEL_CLASS, SECTION_TITLE_CLASS, TEXTAREA_CLASS } from '@/components/ui/control'
import { toast } from '@/components/ui/toast'
import { shortDateTime } from '@/lib/format'
import { taskJumps } from '@/features/relations/taskJumps'
import { cn } from '@/lib/utils'
import { operationFields, REQUESTER_LABEL } from './approvalText'
import { useDecideApproval } from './useGovernanceQueries'

// 一次审批的展示与决定：谁被拦下（执行者 / 评估者）、比中的规则与原因、要做的操作、状态；待批准
// 的可以批准（批注可空）或驳回（理由必填），驳回执行者的申请时还可以连动作一起否决。收件箱、对话
// 时间线与探索图详情共用。执行者与评估者拦法一样：系统停在要做的那次调用之前问人，批准后系统先
// 执行这一次调用，智能体再从停下的地方接着做。人对一个操作的决定在本任务里一直作数，同样的操作
// 不再问第二遍。

const APPROVAL_STATUS: Record<ApprovalStatus, { label: string; color: string }> = {
  pending: { label: '待批准', color: 'var(--status-warning)' },
  approved: { label: '已批准', color: 'var(--status-success)' },
  rejected: { label: '已驳回', color: 'var(--status-error)' },
  withdrawn: { label: '已收回', color: 'var(--status-neutral)' },
}

/** 系统拦得住的范围：工具和参数都相同的操作。换写法、换工具的做法由智能体照人的理由自己守。 */
const SCOPE_TEXT = '系统只拦工具和参数都相同的操作；换写法、换工具的做法由智能体照理由不做，要硬拦另加审批规则。'
/** 批准、驳回与连动作一起否决各自会发生什么（执行者与评估者同一套说法；评估者被驳回的后果另写一句）。 */
const APPROVE_TEXT = '系统执行这次调用，智能体接着做。本任务里同样的操作不再问。'
const REJECT_TEXT = `这次调用不执行，理由交给智能体，动作的其余部分照常做完。${SCOPE_TEXT}评估者被驳回时，这条假设记为无定论。`
const VETO_TEXT = `这个动作整个不做：这次调用与其余步骤都不执行，智能体只把已经查明的事实交回来，理由交给它。${SCOPE_TEXT}`

/** 一次决定：approve 批准；reject 驳回这一次调用；veto 驳回并否决整个动作（只对执行者的申请成立）。 */
type DecisionKind = 'approve' | 'reject' | 'veto'

/** 要人批准 = 待批准且任务进行中（任务结束后挂着的审批不再需要人处理）。 */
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
/** 审批所属任务的去处：它的对话，对话不在了去任务页（审批箱跨任务，点进去要能看到前因后果）。 */
function taskLink(a: ApprovalItem): string {
  const ctx = { taskId: a.task_id, conversationId: a.conversation_id ?? '', source: a.task_source, from: 'task' as const }
  const [jump] = taskJumps(ctx, ['conversation']).concat(taskJumps(ctx, ['task']))
  return jump.to
}

function decisionLine(a: ApprovalItem): string {
  if (a.status === 'withdrawn') return a.decided_at ? `已收回 · ${shortDateTime(a.decided_at)}` : '已收回'
  const head = `${actorLabel(a.decided_by)} ${a.status === 'approved' ? '批准' : a.veto_action ? '驳回并否决动作' : '驳回'}`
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
        <span className="inline-flex items-center gap-1.5 text-xs" style={{ color: status.color }}>
          <i aria-hidden className="h-1.5 w-1.5 rounded-full" style={{ background: status.color }} />
          {a.status === 'pending' && !a.task_active ? '任务已结束' : status.label}
        </span>
        <span className="font-medium text-text">
          {a.rule_code}「{a.rule_name}」
        </span>
        <span className="text-xs text-text-tertiary">拦下了{REQUESTER_LABEL[a.requested_by] ?? a.requested_by}</span>
        <span className="ml-auto text-xs text-text-tertiary">{shortDateTime(a.created_at)}</span>
      </div>
      {showTask && (
        <p className="truncate text-xs text-text-secondary" title={a.task_goal}>
          任务：
          {/* 去处：任务的对话；对话不在了（删除、代理捕获没建成）去任务页。规则见 taskJumps */}
          <Link className="text-text underline-offset-2 hover:underline" to={taskLink(a)}>
            {a.task_goal}
          </Link>
        </p>
      )}
      {a.instruction && <p className="text-xs text-text-secondary">动作：{a.instruction}</p>}
      {a.statement && <p className="text-xs text-text-secondary">验证：{a.statement}</p>}
      {a.reason && <p className="whitespace-pre-wrap break-words text-sm text-text">原因：{a.reason}</p>}
      {(a.operations?.length ?? 0) > 0 && <OperationList operations={a.operations!} />}
      {a.call && (
        <details className="rounded-md border border-border px-3 py-1.5">
          <summary className="cursor-pointer select-none text-xs text-text-tertiary hover:text-text">原始调用：{a.call.tool}</summary>
          <pre tabIndex={0} className="mt-1.5 max-h-64 overflow-auto rounded-md bg-surface-2 px-3 py-2 font-mono text-xs text-text">
            {pretty(a.call.arguments)}
          </pre>
        </details>
      )}
      {a.status !== 'pending' && (a.note || a.decided_by || a.status === 'withdrawn') && (
        <p className="whitespace-pre-wrap text-xs text-text-secondary">{decisionLine(a)}</p>
      )}
      {isActionable(a) && <DecisionButtons approval={a} showTask={showTask} />}
    </div>
  )
}

/**
 * 决定的是哪一件事，在弹层里再写一遍：弹层盖住了后面那一行，标题只有规则名，同一条规则拦下的几次
 * 调用分不开。任务只在跨任务列出时写（对话与探索图里任务就是当前页）；纯文本、各占一行，长的截断，
 * 悬停看全文。
 */
export function ApprovalSubject({ approval: a, showTask }: { approval: ApprovalItem; showTask: boolean }) {
  if (!showTask && !a.instruction && !a.statement) return null
  return (
    <div className="flex min-w-0 flex-col gap-0.5 text-xs text-text-secondary">
      {showTask && (
        <p className="truncate" title={a.task_goal}>
          任务：{a.task_goal}
        </p>
      )}
      {a.instruction && (
        <p className="truncate" title={a.instruction}>
          动作：{a.instruction}
        </p>
      )}
      {a.statement && (
        <p className="truncate" title={a.statement}>
          验证：{a.statement}
        </p>
      )}
    </div>
  )
}

/** 要做的操作：工具与它整理过的参数——人决定的就是这些，「同样的操作」也按它们认。 */
function OperationList({ operations }: { operations: Operation[] }) {
  return (
    <div>
      <h3 className={cn(SECTION_TITLE_CLASS, 'mb-2')}>要做的操作</h3>
      <ul className="flex flex-col gap-2">
        {operations.map((op, i) => (
          <li key={i} className="rounded-md border border-border bg-surface-2 px-3 py-2">
            <p className="font-mono text-xs font-semibold text-text">{op.tool}</p>
            <dl className="mt-1 grid max-h-48 grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 overflow-auto font-mono text-xs" tabIndex={0}>
              {operationFields(op).map(([k, v]) => (
                <div key={k} className="contents">
                  <dt className="text-text-tertiary">{k}</dt>
                  <dd className="whitespace-pre-wrap wrap-anywhere text-text">{v}</dd>
                </div>
              ))}
            </dl>
          </li>
        ))}
      </ul>
    </div>
  )
}

/** 批准（批注可空）、驳回（理由必填）与连动作一起否决（理由必填，只对执行者的申请成立）。 */
function DecisionButtons({ approval: a, showTask }: { approval: ApprovalItem; showTask: boolean }) {
  const decide = useDecideApproval()
  const [open, setOpen] = useState<DecisionKind | null>(null)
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
      { id: a.id, decision: open === 'approve' ? 'approve' : 'reject', note: note.trim(), vetoAction: open === 'veto' },
      {
        onSuccess: () => {
          close()
          toast.success(open === 'approve' ? '已批准' : open === 'veto' ? '已否决动作' : '已驳回')
        },
      },
    )
  }
  const approving = open === 'approve'
  const vetoing = open === 'veto'
  return (
    <div className="flex justify-end gap-2">
      <Button size="sm" variant="ghost" onClick={() => setOpen('reject')}>
        驳回
      </Button>
      {a.requested_by === 'executor' && (
        <Button size="sm" variant="ghost" onClick={() => setOpen('veto')}>
          否决动作
        </Button>
      )}
      <Button size="sm" onClick={() => setOpen('approve')}>
        批准
      </Button>
      <FormDialog
        open={open !== null}
        onOpenChange={(next) => !next && close()}
        title={
          approving
            ? `批准 ${a.rule_code}「${a.rule_name}」`
            : `${vetoing ? '否决动作' : '驳回'} ${a.rule_code}「${a.rule_name}」`
        }
        description={approving ? APPROVE_TEXT : vetoing ? VETO_TEXT : REJECT_TEXT}
        submitLabel={approving ? '确认批准' : vetoing ? '确认否决' : '确认驳回'}
        danger={!approving}
        canSubmit={approving || note.trim() !== ''}
        dirty={note.trim() !== ''}
        pending={decide.isPending}
        error={decide.error ? errorText(decide.error, approving ? '批准失败' : vetoing ? '否决失败' : '驳回失败') : undefined}
        onSubmit={submit}
      >
        <ApprovalSubject approval={a} showTask={showTask} />
        {(a.operations?.length ?? 0) > 0 && <OperationList operations={a.operations!} />}
        <label className={cn('flex flex-col gap-1.5', FIELD_LABEL_CLASS)}>
          {approving ? '批注（可选）' : vetoing ? '否决理由（必填）' : '驳回理由（必填）'}
          <textarea
            className={TEXTAREA_CLASS}
            rows={3}
            value={note}
            maxLength={1000}
            onChange={(e) => setNote(e.target.value)}
            placeholder={approving ? '如：只做这一次，做完先汇报' : vetoing ? '为什么这个动作不要做' : '为什么不允许'}
          />
        </label>
      </FormDialog>
    </div>
  )
}
