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
      className="flex items-start gap-3 rounded-lg border border-border bg-surface px-4 py-3"
    >
      <input
        type="checkbox"
        className={`${CHECKBOX_CLASS} mt-1`}
        aria-label={`选中 ${r.code}`}
        checked={checked}
        onChange={(e) => onCheck(e.target.checked)}
      />
      <Badge variant="outline" size="sm" className="mt-0.5 font-mono">
        {r.code}
      </Badge>
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-1.5">
          <p className="text-sm font-medium text-text">{r.name}</p>
          {r.builtin && (
            <Badge size="sm" color="var(--status-neutral)" dot={false}>
              内置
            </Badge>
          )}
          {r.builtin && r.modified && (
            <Badge size="sm" color="var(--status-info)" dot={false}>
              已自定义
            </Badge>
          )}
          {!r.enabled && (
            <Badge variant="outline" size="sm">
              已停用
            </Badge>
          )}
        </div>
        <p className="mt-0.5 whitespace-pre-wrap text-sm text-text-secondary">{r.description}</p>
        <p className="mt-1 truncate font-mono text-xs text-text-tertiary" title={triggers}>
          {triggers}
        </p>
        {r.scenarios && <p className="mt-1 text-xs text-text-tertiary">仅限：{r.scenarios.map(scenarioName).join('、')}</p>}
      </div>
      <div className="flex flex-shrink-0 items-center gap-1">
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
