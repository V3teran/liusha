import type { ApprovalItem } from '@/api/governance'
import { CHECKBOX_CLASS } from '@/components/ui/control'
import { ApprovalPanel, isActionable } from './ApprovalPanel'

export function ApprovalRow({
  approval: a,
  selectable,
  checked,
  onCheck,
}: {
  approval: ApprovalItem
  // 勾选只为「批准所选」服务：只有列着要人批准的页签才有它（「全部」里勾了也没有去处）
  selectable: boolean
  checked: boolean
  onCheck: (on: boolean) => void
}) {
  const pickable = selectable && isActionable(a)
  return (
    <article aria-label={`审批 ${a.rule_code}`} className="flex gap-3 rounded-lg border border-border bg-surface px-4 py-3">
      {pickable && (
        <input
          type="checkbox"
          className={`${CHECKBOX_CLASS} mt-1`}
          aria-label={`选中审批 ${a.rule_code}：${a.instruction || a.statement || a.task_goal}`}
          checked={checked}
          onChange={(e) => onCheck(e.target.checked)}
        />
      )}
      <ApprovalPanel approval={a} showTask className="min-w-0 flex-1" />
    </article>
  )
}
