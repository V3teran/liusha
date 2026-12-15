import { useEffect, useState } from 'react'
import { errorText } from '@/api/client'
import type { StandingConstraint } from '@/api/governance'
import { Button } from '@/components/ui/Button'
import { InlineError } from '@/components/ui/InlineError'
import { FIELD_LABEL_CLASS, TEXTAREA_CLASS } from '@/components/ui/control'
import { toast } from '@/components/ui/toast'
import { useSaveConstraint } from './useGovernanceQueries'

const MAX_BODY = 500

/** 一条通用约束的行内编辑器。onCancel 放弃（有改动时由调用方确认），onSaved 保存成功后收起。 */
export function ConstraintEditor({
  constraint,
  onCancel,
  onSaved,
  onDirtyChange,
}: {
  constraint: StandingConstraint | null
  onCancel: () => void
  onSaved: () => void
  onDirtyChange: (dirty: boolean) => void
}) {
  const save = useSaveConstraint()
  const [body, setBody] = useState(constraint?.body ?? '')
  const dirty = body.trim() !== (constraint?.body ?? '').trim()
  useEffect(() => onDirtyChange(dirty), [dirty, onDirtyChange])
  const submit = () =>
    save.mutate(
      { id: constraint?.id, body: body.trim(), enabled: constraint?.enabled ?? true },
      {
        onSuccess: () => {
          toast.success(constraint ? `${constraint.code} 已保存` : '通用约束已添加')
          onSaved()
        },
      },
    )
  return (
    <div className="flex flex-col gap-2 rounded-lg border border-accent/40 bg-surface px-4 py-3">
      <label className={`flex flex-col gap-1.5 ${FIELD_LABEL_CLASS}`}>
        {constraint ? `编辑 ${constraint.code}` : '新的通用约束'}
        <textarea
          className={TEXTAREA_CLASS}
          rows={3}
          maxLength={MAX_BODY}
          value={body}
          autoFocus
          placeholder="例如：不得删除或修改目标上的业务数据"
          onChange={(e) => setBody(e.target.value)}
        />
      </label>
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs tabular-nums text-text-tertiary">
          {[...body].length} / {MAX_BODY}
        </span>
        <div className="flex gap-2">
          <Button size="sm" variant="ghost" onClick={onCancel} disabled={save.isPending}>
            取消
          </Button>
          <Button size="sm" onClick={submit} disabled={save.isPending || body.trim() === ''}>
            {save.isPending ? '保存中…' : '保存'}
          </Button>
        </div>
      </div>
      {save.error && <InlineError>{errorText(save.error, '保存失败')}</InlineError>}
    </div>
  )
}
