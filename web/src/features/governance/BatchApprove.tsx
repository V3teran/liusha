import { useState } from 'react'
import { errorText } from '@/api/client'
import { Button } from '@/components/ui/Button'
import { FormDialog } from '@/components/ui/FormDialog'
import { TEXTAREA_CLASS } from '@/components/ui/control'
import { toast } from '@/components/ui/toast'
import { useDecideApproval } from './useGovernanceQueries'

/** 批准所选：逐条提交，同一条批注交给每一个被拦下的智能体。没能批准的留下原因（多半是已被处理或已收回）。 */
export function BatchApprove({ ids, onDone }: { ids: string[]; onDone: () => void }) {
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
    for (const id of ids) {
      try {
        await decide.mutateAsync({ id, decision: 'approve', note: note.trim(), vetoAction: false })
      } catch (e) {
        failed++
        if (!firstReason) firstReason = errorText(e, '批准失败')
      }
    }
    setPending(false)
    if (failed > 0) {
      setError(
        failed === ids.length
          ? `${failed} 条都没能批准：${firstReason}`
          : `${failed} 条没能批准，其余已批准。原因：${firstReason}`,
      )
      return
    }
    toast.success(`已批准 ${ids.length} 条`)
    setOpen(false)
    setNote('')
    onDone()
  }
  return (
    <>
      <Button size="sm" variant="ghost" disabled={ids.length === 0} onClick={() => setOpen(true)}>
        批准所选{ids.length > 0 ? `（${ids.length}）` : ''}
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
        title={`批准 ${ids.length} 条审批`}
        description="系统逐条执行被拦下的调用，智能体接着做。本任务里同样的操作不再问。"
        submitLabel="确认批准"
        canSubmit={ids.length > 0}
        pending={pending}
        error={error}
        onSubmit={() => void submit()}
      >
        <label className="flex flex-col gap-1.5 text-xs font-medium text-text-secondary">
          批注（可选）
          <textarea className={TEXTAREA_CLASS} rows={3} maxLength={1000} value={note} onChange={(e) => setNote(e.target.value)} />
        </label>
      </FormDialog>
    </>
  )
}
