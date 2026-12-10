import { useState } from 'react'
import { errorText } from '@/api/client'
import { FormDialog } from '@/components/ui/FormDialog'
import { TEXTAREA_CLASS } from '@/components/ui/control'
import { toast } from '@/components/ui/toast'
import { useUpdateBatchConstraints } from '@/features/governance/useGovernanceQueries'

const MAX_RUNES = 2000

// 改写批次约束：约束落在批次上，同一批的全部任务从下一次推理起按新约束做；进行中的任务在
// 时间线上收到一条回执。
export function BatchConstraintsDialog({
  open,
  onOpenChange,
  assignmentId,
  assignmentTitle,
  assignmentTotal,
  current,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  assignmentId: string
  assignmentTitle: string
  assignmentTotal: number
  current: string
}) {
  const update = useUpdateBatchConstraints()
  // 调用方打开时才挂载它：表单从当前值起，上次没保存的草稿不带过来
  const [text, setText] = useState(current)
  return (
    <FormDialog
      open={open}
      onOpenChange={onOpenChange}
      title="批次约束"
      description={`批次「${assignmentTitle}」的 ${assignmentTotal} 个任务共用这段约束，改了从下一次推理起生效。`}
      submitLabel="保存约束"
      canSubmit={text.trim() !== current.trim()}
      dirty={text.trim() !== current.trim()}
      pending={update.isPending}
      error={update.error ? errorText(update.error, '保存失败') : undefined}
      onSubmit={() =>
        update.mutate(
          { assignmentId, constraints: text.trim() },
          {
            onSuccess: () => {
              toast.success('批次约束已保存')
              onOpenChange(false)
            },
          },
        )
      }
    >
      <textarea
        aria-label="批次约束"
        className={TEXTAREA_CLASS}
        rows={5}
        maxLength={MAX_RUNES}
        value={text}
        onChange={(e) => setText(e.target.value)}
        placeholder="这一批任务要守住的边界；清空即只遵守通用约束"
      />
    </FormDialog>
  )
}
