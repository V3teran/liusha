import { useState } from 'react'
import { Plus } from 'lucide-react'
import { errorText } from '@/api/client'
import type { ApprovalRule } from '@/api/governance'
import { PageHeader } from '@/components/PageHeader'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { confirmAction } from '@/components/ui/confirm'
import { EmptyState } from '@/components/ui/EmptyState'
import { ErrorState } from '@/components/ui/ErrorState'
import { InlineError } from '@/components/ui/InlineError'
import { LoadingState } from '@/components/ui/LoadingState'
import { Switch } from '@/components/ui/Switch'
import { ToggleChip } from '@/components/ui/ToggleChip'
import { FIELD_LABEL_CLASS, INPUT_CLASS, TEXTAREA_CLASS } from '@/components/ui/control'
import { toast } from '@/components/ui/toast'
import { describeTriggers } from '@/features/governance/approvalText'
import { TriggersEditor, fromDrafts, newTrigger, toDrafts, triggersProblem, type TriggerDraft } from '@/features/governance/TriggersEditor'
import {
  useApprovalCatalog,
  useApprovalRules,
  useDeleteApprovalRule,
  useRestoreApprovalRule,
  useSaveApprovalRule,
} from '@/features/governance/useGovernanceQueries'
import { useScenarioOptions } from '@/features/scenarios/useScenarioQueries'

// 「审批规则」页（/approval-rules）：哪些操作做之前要先经人批准，逐条管理。每条有永久编号
// （H1…）、说明（为什么要先问人）、触发条件（哪个工具、参数满足什么条件）与适用场景。执行者、
// 评估者每次对外做事之前，系统拿规则逐条比，比中了就停下来问人——不调模型，只认规则里写明的。
// 出厂规则标「出厂」（改过的再标「已改」），删除后列在「已删除的出厂规则」里、可恢复。改了从下
// 一次操作起生效。

const MAX_NAME = 40
const MAX_DESCRIPTION = 300

export function ApprovalRulesPage() {
  const q = useApprovalRules()
  const [editing, setEditing] = useState<string | 'new' | null>(null)
  const all = q.data ?? []
  const rules = all.filter((r) => !r.deleted)
  const deleted = all.filter((r) => r.deleted)

  return (
    <div className="flex h-full min-h-0 flex-col">
      <PageHeader title="审批规则">
        {editing !== 'new' && (
          <Button size="sm" onClick={() => setEditing('new')}>
            <Plus />
            新建
          </Button>
        )}
      </PageHeader>
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto flex max-w-4xl flex-col gap-3 px-6 py-6">
          <p className="text-xs text-text-secondary">执行者、评估者对外操作前逐条比对，比中即暂停、等你批准。同一任务里，同样的操作只问一次。</p>
          {editing === 'new' && <RuleEditor rule={null} onDone={() => setEditing(null)} />}
          {q.isLoading ? (
            <LoadingState className="py-12" />
          ) : q.isError ? (
            <ErrorState message={errorText(q.error, '读取审批规则失败')} onRetry={() => void q.refetch()} />
          ) : rules.length === 0 && editing !== 'new' ? (
            <EmptyState kind="empty" noun="审批规则" hint="点「新建」添加。" />
          ) : (
            rules.map((r) =>
              editing === r.id ? (
                <RuleEditor key={r.id} rule={r} onDone={() => setEditing(null)} />
              ) : (
                <RuleRow key={r.id} rule={r} onEdit={() => setEditing(r.id)} />
              ),
            )
          )}
          {deleted.length > 0 && <DeletedBuiltins rules={deleted} />}
        </div>
      </div>
    </div>
  )
}

function RuleRow({ rule: r, onEdit }: { rule: ApprovalRule; onEdit: () => void }) {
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
      className={'flex items-start gap-3 rounded-lg border border-border bg-surface px-4 py-3 ' + (r.enabled ? '' : 'opacity-60')}
    >
      <Badge variant="outline" size="sm" className="mt-0.5 font-mono">
        {r.code}
      </Badge>
      <div className="min-w-0 flex-1">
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
function DeletedBuiltins({ rules }: { rules: ApprovalRule[] }) {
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

function RuleEditor({ rule, onDone }: { rule: ApprovalRule | null; onDone: () => void }) {
  const save = useSaveApprovalRule()
  const scenarios = useScenarioOptions()
  const catalog = useApprovalCatalog()
  const [name, setName] = useState(rule?.name ?? '')
  const [description, setDescription] = useState(rule?.description ?? '')
  const [triggers, setTriggers] = useState<TriggerDraft[]>(() => (rule ? toDrafts(rule.triggers) : [newTrigger()]))
  // null = 全部任务；数组 = 只适用于这些场景的任务
  const [picked, setPicked] = useState<string[] | null>(rule?.scenarios ?? null)
  const togglePick = (code: string) =>
    setPicked((cur) => ((cur ?? []).includes(code) ? (cur ?? []).filter((c) => c !== code) : [...(cur ?? []), code]))
  const scoped = picked !== null
  const problem = triggersProblem(triggers)
  const canSubmit = name.trim() !== '' && description.trim() !== '' && problem === null && (!scoped || picked.length > 0)
  const submit = () =>
    save.mutate(
      {
        id: rule?.id,
        draft: {
          name: name.trim(),
          description: description.trim(),
          triggers: fromDrafts(triggers),
          scenarios: picked,
          enabled: rule?.enabled ?? true,
        },
      },
      {
        onSuccess: () => {
          toast.success(rule ? `${rule.code} 已保存` : '审批规则已添加')
          onDone()
        },
      },
    )
  return (
    <div
      role="form"
      aria-label={rule ? `编辑审批规则 ${rule.code}` : '新的审批规则'}
      className="flex flex-col gap-3 rounded-lg border border-accent/40 bg-surface px-4 py-3"
    >
      <label className={`flex flex-col gap-1.5 ${FIELD_LABEL_CLASS}`}>
        名称
        <input className={INPUT_CLASS} maxLength={MAX_NAME} value={name} autoFocus placeholder="如：删库删表" onChange={(e) => setName(e.target.value)} />
      </label>
      <label className={`flex flex-col gap-1.5 ${FIELD_LABEL_CLASS}`}>
        说明
        <textarea
          className={TEXTAREA_CLASS}
          rows={2}
          maxLength={MAX_DESCRIPTION}
          value={description}
          placeholder="为什么要先问你，如：DROP TABLE 会删光数据，无法恢复"
          onChange={(e) => setDescription(e.target.value)}
        />
      </label>
      <fieldset className="flex flex-col gap-1.5">
        <legend className={`mb-1.5 ${FIELD_LABEL_CLASS}`}>触发条件（满足任一即拦）</legend>
        {catalog.isLoading ? (
          <LoadingState className="py-4" />
        ) : catalog.isError ? (
          <ErrorState className="py-4" message={errorText(catalog.error, '读取工具清单失败')} onRetry={() => void catalog.refetch()} />
        ) : (
          <TriggersEditor catalog={catalog.data ?? []} value={triggers} onChange={setTriggers} />
        )}
      </fieldset>
      <fieldset className="flex flex-col gap-1.5">
        <legend className={FIELD_LABEL_CLASS}>适用范围</legend>
        <label className="flex items-center gap-2 text-sm text-text">
          <Switch checked={!scoped} aria-label="全部任务" onCheckedChange={(all) => setPicked(all ? null : [])} />
          全部任务
        </label>
        {scoped && (
          <div className="flex flex-wrap gap-1.5">
            {(scenarios.data ?? []).map((s) => (
              <ToggleChip key={s.code} pressed={picked.includes(s.code)} onClick={() => togglePick(s.code)}>
                {s.name}
                {s.enabled ? '' : '（已停用）'}
              </ToggleChip>
            ))}
            {picked.length === 0 && <span className="text-xs text-text-tertiary">至少选一个场景</span>}
          </div>
        )}
      </fieldset>
      <div className="flex items-center justify-end gap-2">
        {problem && <span className="mr-auto text-xs text-text-tertiary">{problem}</span>}
        <Button size="sm" variant="ghost" onClick={onDone} disabled={save.isPending}>
          取消
        </Button>
        <Button size="sm" onClick={submit} disabled={save.isPending || !canSubmit}>
          {save.isPending ? '保存中…' : '保存'}
        </Button>
      </div>
      {save.error && <InlineError>{errorText(save.error, '保存失败')}</InlineError>}
    </div>
  )
}
