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
import { useApprovalRules, useDeleteApprovalRule, useSaveApprovalRule } from '@/features/governance/useGovernanceQueries'
import { useScenarioOptions } from '@/features/scenarios/useScenarioQueries'

// 「审批规则」页（/approval-rules）：做哪类操作之前要先经人批准，逐条管理。每条有永久编号
// （H1…）与适用场景；执行者只能引用适用于本任务的规则申请批准——没有规则就没有审批。
// 改了从下一次执行起生效。

const MAX_NAME = 40
const MAX_CONDITION = 500

export function ApprovalRulesPage() {
  const q = useApprovalRules()
  const save = useSaveApprovalRule()
  const remove = useDeleteApprovalRule()
  const scenarios = useScenarioOptions()
  const [editing, setEditing] = useState<string | 'new' | null>(null)
  const rules = q.data ?? []
  const scenarioName = (code: string) => scenarios.data?.find((s) => s.code === code)?.name ?? code

  const toggle = (r: ApprovalRule, enabled: boolean) =>
    save.mutate(
      { id: r.id, draft: { name: r.name, condition: r.condition, scenarios: r.scenarios, enabled } },
      { onError: (e) => toast.error(errorText(e, enabled ? '启用失败' : '停用失败')) },
    )

  const onDelete = async (r: ApprovalRule) => {
    const ok = await confirmAction({
      title: `删除审批规则 ${r.code}「${r.name}」？`,
      message: '删除后执行者不能再引用它申请批准；已发起的审批保留申请时的规则原文。编号不会被复用。',
      confirmLabel: '确认删除',
      danger: true,
    })
    if (!ok) return
    remove.mutate(r.id, { onError: (e) => toast.error(errorText(e, '删除失败')) })
  }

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
          <p className="text-xs text-text-secondary">
            执行者在做符合规则的操作之前会停下来申请批准，批准后系统按申请原样执行；评估者复现之前会核对假设的复现配方，含规则所指操作的同样先申请。
            没有规则时智能体完全自主运行；规则写得越具体，打扰越少。
          </p>
          {editing === 'new' && <RuleEditor rule={null} onDone={() => setEditing(null)} />}
          {q.isLoading ? (
            <LoadingState className="py-12" />
          ) : q.isError ? (
            <ErrorState message={errorText(q.error, '读取审批规则失败')} onRetry={() => void q.refetch()} />
          ) : rules.length === 0 && editing !== 'new' ? (
            <EmptyState kind="empty" noun="审批规则" hint="点「新建」添加一条：写清什么样的操作要先经人批准。" />
          ) : (
            rules.map((r) =>
              editing === r.id ? (
                <RuleEditor key={r.id} rule={r} onDone={() => setEditing(null)} />
              ) : (
                <article
                  key={r.id}
                  aria-label={`审批规则 ${r.code}`}
                  className={'flex items-start gap-3 rounded-lg border border-border bg-surface px-4 py-3 ' + (r.enabled ? '' : 'opacity-60')}
                >
                  <Badge variant="outline" size="sm" className="mt-0.5 font-mono">
                    {r.code}
                  </Badge>
                  <div className="min-w-0 flex-1">
                    <p className="text-sm font-medium text-text">{r.name}</p>
                    <p className="mt-0.5 whitespace-pre-wrap text-sm text-text-secondary">{r.condition}</p>
                    <p className="mt-1 text-xs text-text-tertiary">
                      适用：{r.scenarios ? r.scenarios.map(scenarioName).join('、') : '全部任务'}
                    </p>
                  </div>
                  <div className="flex flex-shrink-0 items-center gap-1">
                    <Switch
                      checked={r.enabled}
                      disabled={save.isPending}
                      aria-label={`${r.enabled ? '停用' : '启用'} ${r.code}`}
                      onCheckedChange={(v) => toggle(r, v)}
                    />
                    <Button size="xs" variant="ghost" onClick={() => setEditing(r.id)}>
                      编辑
                    </Button>
                    <Button size="xs" variant="ghost" disabled={remove.isPending} onClick={() => void onDelete(r)}>
                      删除
                    </Button>
                  </div>
                </article>
              ),
            )
          )}
        </div>
      </div>
    </div>
  )
}

function RuleEditor({ rule, onDone }: { rule: ApprovalRule | null; onDone: () => void }) {
  const save = useSaveApprovalRule()
  const scenarios = useScenarioOptions()
  const [name, setName] = useState(rule?.name ?? '')
  const [condition, setCondition] = useState(rule?.condition ?? '')
  // null = 全部任务；数组 = 只适用于这些场景的任务
  const [picked, setPicked] = useState<string[] | null>(rule?.scenarios ?? null)
  const togglePick = (code: string) =>
    setPicked((cur) => ((cur ?? []).includes(code) ? (cur ?? []).filter((c) => c !== code) : [...(cur ?? []), code]))
  const scoped = picked !== null
  const canSubmit = name.trim() !== '' && condition.trim() !== '' && (!scoped || picked.length > 0)
  const submit = () =>
    save.mutate(
      {
        id: rule?.id,
        draft: { name: name.trim(), condition: condition.trim(), scenarios: picked, enabled: rule?.enabled ?? true },
      },
      {
        onSuccess: () => {
          toast.success(rule ? `${rule.code} 已保存` : '审批规则已添加')
          onDone()
        },
      },
    )
  return (
    <div className="flex flex-col gap-3 rounded-lg border border-accent/40 bg-surface px-4 py-3">
      <label className={`flex flex-col gap-1.5 ${FIELD_LABEL_CLASS}`}>
        名称
        <input className={INPUT_CLASS} maxLength={MAX_NAME} value={name} autoFocus placeholder="例如：改动数据" onChange={(e) => setName(e.target.value)} />
      </label>
      <label className={`flex flex-col gap-1.5 ${FIELD_LABEL_CLASS}`}>
        触发条件：什么样的操作要先申请批准
        <textarea
          className={TEXTAREA_CLASS}
          rows={3}
          maxLength={MAX_CONDITION}
          value={condition}
          placeholder="例如：会新增、修改或删除目标上业务数据的请求，测试账号自己的数据除外"
          onChange={(e) => setCondition(e.target.value)}
        />
      </label>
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
      <div className="flex justify-end gap-2">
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
