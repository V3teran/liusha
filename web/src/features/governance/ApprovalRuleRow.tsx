import { errorText } from '@/api/client'
import type { ApprovalRule } from '@/api/governance'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { confirmAction } from '@/components/ui/confirm'
import { CHECKBOX_CLASS } from '@/components/ui/control'
import { Switch } from '@/components/ui/Switch'
import { toast } from '@/components/ui/toast'
import { useScenarioOptions } from '@/features/scenarios/useScenarioQueries'
import { describeTriggers } from './approvalText'
import { useDeleteApprovalRule, useSaveApprovalRule } from './useGovernanceQueries'

export function ApprovalRuleRow({
  rule: r,
  checked,
  onCheck,
  onEdit,
}: {
  rule: ApprovalRule
  checked: boolean
  onCheck: (on: boolean) => void
  onEdit: () => void
}) {
  const save = useSaveApprovalRule()
  const remove = useDeleteApprovalRule()
  const scenarios = useScenarioOptions()
  const scenarioName = (code: string) => scenarios.data?.find((s) => s.code === code)?.name ?? code
  const triggers = describeTriggers(r.triggers)

  const toggle = (enabled: boolean) =>
    save.mutate(
      { id: r.id, draft: { name: r.name, description: r.description, triggers: r.triggers, scenarios: r.scenarios, enabled } },
      {
        onSuccess: () => toast.success(`${r.code} 已${enabled ? '启用' : '停用'}`),
        onError: (e) => toast.error(errorText(e, enabled ? '启用失败' : '停用失败')),
      },
    )

  const onDelete = async () => {
    const ok = await confirmAction({
      title: `删除审批规则 ${r.code}「${r.name}」？`,
      message: r.builtin ? '可在「已删除的内置规则」中恢复。' : '删除后不可恢复。',
      confirmLabel: '确认删除',
      danger: true,
    })
    if (!ok) return
    remove.mutate(r.id, { onError: (e) => toast.error(errorText(e, '删除失败')) })
  }

  return (
    <article
      aria-label={`审批规则 ${r.code}`}
      className="grid grid-cols-[auto_auto_minmax(0,1fr)_auto] items-start gap-x-3 gap-y-2 rounded-lg border border-border bg-surface px-4 py-3 max-sm:grid-cols-[auto_auto_minmax(0,1fr)]"
    >
      <input
        type="checkbox"
        className={`${CHECKBOX_CLASS} mt-1`}
        aria-label={`选中 ${r.code}`}
        checked={checked}
        onChange={(e) => onCheck(e.target.checked)}
      />
      <Badge className="mt-0.5">
        {r.code}
      </Badge>
      <div className="min-w-0">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <p className="text-sm font-medium text-text">{r.name}</p>
          {r.builtin && <span className="text-xs text-text-tertiary">内置</span>}
          {r.builtin && r.modified && <span className="text-xs text-text-tertiary">已自定义</span>}
        </div>
        <p className="mt-0.5 whitespace-pre-wrap text-sm text-text-secondary">{r.description}</p>
        {/* 触发条件是规则的全部内容，折行写全：此前单行截断，八条出厂规则在 1440 宽下全被截掉后半，
            要害的正则只剩开头。正则没有空格，要能从中间断 */}
        <p className="mt-1 font-mono text-xs wrap-anywhere text-text-tertiary">{triggers}</p>
        {r.scenarios && <p className="mt-1 text-xs text-text-tertiary">仅限：{r.scenarios.map(scenarioName).join('、')}</p>}
      </div>
      {/* 窄屏开关与两个按钮换到正文下一行：留在右侧会把说明挤成一条窄缝（规则为什么要先问人正写在说明里） */}
      <div className="flex items-center gap-1 max-sm:col-start-3 max-sm:row-start-2">
        <Switch checked={r.enabled} disabled={save.isPending} aria-label={`${r.enabled ? '停用' : '启用'} ${r.code}`} onCheckedChange={toggle} />
        <Button size="xs" variant="ghost" onClick={onEdit}>
          编辑
        </Button>
        <Button size="xs" variant="ghost" disabled={remove.isPending} onClick={() => void onDelete()}>
          删除
        </Button>
      </div>
    </article>
  )
}
