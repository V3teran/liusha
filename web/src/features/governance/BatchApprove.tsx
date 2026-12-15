import { useState } from 'react'
import { errorText } from '@/api/client'
import type { ApprovalItem } from '@/api/governance'
import { Button } from '@/components/ui/Button'
import { FormDialog } from '@/components/ui/FormDialog'
import { FIELD_LABEL_CLASS, TEXTAREA_CLASS } from '@/components/ui/control'
import { toast } from '@/components/ui/toast'
import { ApprovalSubject } from './ApprovalPanel'
import { operationLine, REQUESTER_LABEL } from './approvalText'
import { useDecideApproval } from './useGovernanceQueries'

/**
 * 批准所选：逐条提交，同一条批注交给每一个被拦下的智能体。没能批准的留下原因（多半是已被处理或已收回）。
 * 弹层里逐条列出要批准的是什么（规则、任务、动作或验证的假设、要做的操作）：勾选在弹层后面的列表里，
 * 打开弹层就看不到了。
 */
export function BatchApprove({ approvals, onDone }: { approvals: ApprovalItem[]; onDone: () => void }) {
  const decide = useDecideApproval()
  const [open, setOpen] = useState(false)
  const [note, setNote] = useState('')
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<string>()
  const submit = async () => {
    setPending(true)
    setError(undefined)
    let failed = 0
    let firstReason = ''
    for (const a of approvals) {
      try {
        await decide.mutateAsync({ id: a.id, decision: 'approve', note: note.trim(), vetoAction: false })
      } catch (e) {
        failed++
        if (!firstReason) firstReason = errorText(e, '批准失败')
      }
    }
    setPending(false)
    if (failed > 0) {
      setError(
        failed === approvals.length
          ? `${failed} 条都没能批准：${firstReason}`
          : `${failed} 条没能批准，其余已批准。原因：${firstReason}`,
      )
      return
    }
    toast.success(`已批准 ${approvals.length} 条`)
    setOpen(false)
    setNote('')
    onDone()
  }
  return (
    <>
      <Button size="sm" variant="ghost" disabled={approvals.length === 0} onClick={() => setOpen(true)}>
        批准所选{approvals.length > 0 ? `（${approvals.length}）` : ''}
      </Button>
      <FormDialog
        open={open}
        // 关掉即放弃这一次：批注与上次的失败原因不留到下一次打开
        onOpenChange={(next) => {
          if (next) return
          setOpen(false)
          setNote('')
          setError(undefined)
        }}
        dirty={note.trim() !== ''}
        title={`批准 ${approvals.length} 条审批`}
        description="系统逐条执行被拦下的调用，智能体接着做。本任务里同样的操作不再问。"
        submitLabel="确认批准"
        canSubmit={approvals.length > 0}
        pending={pending}
        error={error}
        onSubmit={() => void submit()}
      >
        <ul aria-label="要批准的审批" tabIndex={0} className="flex max-h-60 flex-col gap-1.5 overflow-auto">
          {approvals.map((a) => (
            <li key={a.id} className="flex flex-col gap-1 rounded-md border border-border bg-surface-2 px-3 py-2">
              <p className="text-xs font-medium text-text">
                {a.rule_code}「{a.rule_name}」
                <span className="ml-2 font-normal text-text-tertiary">拦下了{REQUESTER_LABEL[a.requested_by] ?? a.requested_by}</span>
              </p>
              <ApprovalSubject approval={a} showTask />
              {(a.operations ?? []).map((op, i) => (
                <p key={i} className="truncate font-mono text-xs text-text" title={operationLine(op, Infinity)}>
                  {operationLine(op)}
                </p>
              ))}
            </li>
          ))}
        </ul>
        <label className={`flex flex-col gap-1.5 ${FIELD_LABEL_CLASS}`}>
          批注（可选）
          <textarea className={TEXTAREA_CLASS} rows={3} maxLength={1000} value={note} onChange={(e) => setNote(e.target.value)} />
        </label>
      </FormDialog>
    </>
  )
}
