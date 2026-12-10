import { errorText } from '@/api/client'
import type { ApprovalRule, RuleBatchAction } from '@/api/governance'
import { Button } from '@/components/ui/Button'
import { confirmAction } from '@/components/ui/confirm'
import { CHECKBOX_CLASS } from '@/components/ui/control'
import { toast } from '@/components/ui/toast'
import { useBatchApprovalRules } from './useGovernanceQueries'

/** 全选与批量操作：勾了几条就出现「启用 / 停用 / 删除」，后端一次做完（要么都成、要么都不成）。 */
export function ApprovalRuleBatchBar({
  rules,
  selected,
  onSelectAll,
  onDone,
}: {
  rules: ApprovalRule[]
  selected: ApprovalRule[]
  onSelectAll: (on: boolean) => void
  onDone: () => void
}) {
  const batch = useBatchApprovalRules()
  const all = selected.length === rules.length
  const some = selected.length > 0 && !all
  const ids = selected.map((r) => r.id)

  const run = (action: RuleBatchAction, done: string) =>
    batch.mutate(
      { ids, action },
      {
        onSuccess: (n) => {
          toast.success(`${done} ${n} 条`)
          onDone()
        },
        onError: (e) => toast.error(errorText(e, `${done}失败`)),
      },
    )

  const onDelete = async () => {
    const builtin = selected.filter((r) => r.builtin).length
    const custom = selected.length - builtin
    const parts = [
      builtin > 0 ? `${builtin} 条内置规则可在「已删除的内置规则」中恢复` : '',
      custom > 0 ? `${custom} 条自建规则删除后不可恢复` : '',
    ].filter(Boolean)
    const ok = await confirmAction({
      title: `删除 ${selected.length} 条审批规则？`,
      message: parts.join('；') + '。',
      confirmLabel: '确认删除',
      danger: true,
    })
    if (ok) run('delete', '已删除')
  }

  return (
    <div className="flex min-h-9 items-center gap-3 px-4">
      <label className="flex cursor-pointer items-center gap-2 text-xs text-text-secondary">
        <input
          type="checkbox"
          className={CHECKBOX_CLASS}
          checked={all}
          ref={(el) => {
            if (el) el.indeterminate = some
          }}
          onChange={(e) => onSelectAll(e.target.checked)}
        />
        {selected.length > 0 ? `已选 ${selected.length} 条` : '全选'}
      </label>
      {selected.length > 0 && (
        <div role="toolbar" aria-label="批量操作" className="ml-auto flex items-center gap-1">
          <Button size="xs" variant="secondary" disabled={batch.isPending} onClick={() => run('enable', '已启用')}>
            启用
          </Button>
          <Button size="xs" variant="secondary" disabled={batch.isPending} onClick={() => run('disable', '已停用')}>
            停用
          </Button>
          <Button size="xs" variant="ghost" disabled={batch.isPending} onClick={() => void onDelete()}>
            删除
          </Button>
        </div>
      )}
    </div>
  )
}
