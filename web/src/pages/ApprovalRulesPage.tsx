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
          <p className="text-xs leading-relaxed text-text-secondary">
            系统在执行者、评估者每次对外做事（发请求、跑命令、开浏览器、抓网页）之前，拿这些规则逐条比，比中了就停下来问你；不调模型，只认规则里写明的。
            你对一个操作的决定在本任务里一直作数，同样的操作不再问第二遍。出厂带几条拦破坏性操作的规则（如删系统目录、格式化磁盘、关机），可停用、修改。
          </p>
          {editing === 'new' && <RuleEditor rule={null} onDone={() => setEditing(null)} />}
          {q.isLoading ? (
            <LoadingState className="py-12" />
          ) : q.isError ? (
            <ErrorState message={errorText(q.error, '读取审批规则失败')} onRetry={() => void q.refetch()} />
          ) : rules.length === 0 && editing !== 'new' ? (
            <EmptyState kind="empty" noun="审批规则" hint="点「新建」添加一条：写清哪个工具、参数满足什么条件时要先问你。" />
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
      message: r.builtin
        ? '删除后它不再生效，可以在下方「已删除的出厂规则」里恢复。已经发起的审批不受影响。'
        : '删除后这类操作不再需要你批准；已经发起的审批不受影响。编号不会被复用。',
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
        <p className="mt-1 break-all text-xs text-text-secondary">
          <span className="text-text-tertiary">拦：</span>
          {describeTriggers(r.triggers)}
        </p>
        <p className="mt-1 text-xs text-text-tertiary">适用：{r.scenarios ? r.scenarios.map(scenarioName).join('、') : '全部任务'}</p>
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
        <input className={INPUT_CLASS} maxLength={MAX_NAME} value={name} autoFocus placeholder="例如：删库删表" onChange={(e) => setName(e.target.value)} />
      </label>
      <label className={`flex flex-col gap-1.5 ${FIELD_LABEL_CLASS}`}>
        说明：为什么这类操作要先问你（智能体也看得到）
        <textarea
          className={TEXTAREA_CLASS}
          rows={2}
          maxLength={MAX_DESCRIPTION}
          value={description}
          placeholder="例如：DROP TABLE、TRUNCATE 这类操作会把数据一次删光，找不回来"
          onChange={(e) => setDescription(e.target.value)}
        />
      </label>
      <fieldset className="flex flex-col gap-1.5">
        <legend className={`mb-1.5 ${FIELD_LABEL_CLASS}`}>什么样的操作要先问你（满足任意一条即停下）</legend>
        {catalog.isLoading ? (
          <LoadingState className="py-4" />
        ) : catalog.isError ? (
          <ErrorState className="py-4" message={errorText(catalog.error, '读取工具清单失败')} onRetry={() => void catalog.refetch()} />
        ) : (
          <TriggersEditor catalog={catalog.data ?? []} value={triggers} onChange={setTriggers} />
        )}
      </fieldset>
      <fieldset className="flex flex-col gap-1.5">
        <legend className={FIELD_LABEL_CLASS}>适用</legend>
        <label className="flex items-center gap-2 text-sm text-text">
          <Switch checked={!scoped} aria-label="对全部任务生效" onCheckedChange={(all) => setPicked(all ? null : [])} />
          对全部任务生效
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
