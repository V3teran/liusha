import { errorText } from '@/api/client'
import type { ApprovalRule, RuleBatchAction } from '@/api/governance'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { confirmAction } from '@/components/ui/confirm'
import { Switch } from '@/components/ui/Switch'
import { FIELD_LABEL_CLASS } from '@/components/ui/control'
import { toast } from '@/components/ui/toast'
import { useScenarioOptions } from '@/features/scenarios/useScenarioQueries'
import { describeTriggers } from './approvalText'
import { useBatchApprovalRules, useDeleteApprovalRule, useRestoreApprovalRule, useSaveApprovalRule } from './useGovernanceQueries'

// 「审批规则」页的列表部分：批量操作条、逐条规则、已删除的出厂规则。

const CHECKBOX_CLASS = 'h-4 w-4 flex-shrink-0 cursor-pointer accent-[var(--accent)]'

/** 全选与批量操作：勾了几条就出现「启用 / 停用 / 删除」，后端一次做完（要么都成、要么都不成）。 */
export function BatchBar({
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
      builtin > 0 ? `${builtin} 条出厂规则可在「已删除的出厂规则」中恢复` : '',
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
          aria-label="全选"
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

export function RuleRow({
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
      message: r.builtin ? '可在「已删除的出厂规则」中恢复。' : '删除后不可恢复。',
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
      {/* 停用的规则内容压暗，勾选框与开关保持原样：它们正是要操作的东西 */}
      <Badge variant="outline" size="sm" className={'mt-0.5 font-mono ' + (r.enabled ? '' : 'opacity-60')}>
        {r.code}
      </Badge>
      <div className={'min-w-0 flex-1 ' + (r.enabled ? '' : 'opacity-60')}>
        <div className="flex flex-wrap items-center gap-1.5">
          <p className="text-sm font-medium text-text">{r.name}</p>
          {r.builtin && (
            <Badge size="sm" color="var(--status-neutral)" dot={false}>
              出厂
            </Badge>
          )}
          {r.builtin && r.modified && (
            <Badge size="sm" color="var(--status-info)" dot={false}>
              已改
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

/** 已删除的出厂规则：不生效，可逐条恢复（恢复成删除前的样子）。 */
export function DeletedBuiltins({ rules }: { rules: ApprovalRule[] }) {
  const restore = useRestoreApprovalRule()
  return (
    <section aria-label="已删除的出厂规则" className="mt-4 flex flex-col gap-2">
      <h2 className={FIELD_LABEL_CLASS}>已删除的出厂规则</h2>
      {rules.map((r) => (
        <article
          key={r.id}
          aria-label={`已删除的审批规则 ${r.code}`}
          className="flex items-start gap-3 rounded-lg border border-dashed border-border px-4 py-3"
        >
          <Badge variant="outline" size="sm" className="mt-0.5 font-mono text-text-tertiary">
            {r.code}
          </Badge>
          <div className="min-w-0 flex-1">
            <p className="text-sm text-text-secondary">{r.name}</p>
            <p className="mt-0.5 whitespace-pre-wrap text-xs text-text-tertiary">{r.description}</p>
          </div>
          <Button
            size="xs"
            variant="secondary"
            disabled={restore.isPending}
            onClick={() =>
              restore.mutate(r.id, {
                onSuccess: () => toast.success(`${r.code} 已恢复`),
                onError: (e) => toast.error(errorText(e, '恢复失败')),
              })
            }
          >
            恢复
          </Button>
        </article>
      ))}
    </section>
  )
}
