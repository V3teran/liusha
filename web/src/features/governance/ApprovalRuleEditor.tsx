import { useEffect, useState } from 'react'
import { errorText } from '@/api/client'
import type { ApprovalRule } from '@/api/governance'
import { Button } from '@/components/ui/Button'
import { InlineError } from '@/components/ui/InlineError'
import { Switch } from '@/components/ui/Switch'
import { ToggleChip } from '@/components/ui/ToggleChip'
import { FIELD_LABEL_CLASS, INPUT_CLASS, TEXTAREA_CLASS } from '@/components/ui/control'
import { toast } from '@/components/ui/toast'
import { useScenarioOptions } from '@/features/scenarios/useScenarioQueries'
import { TriggersEditor, fromDrafts, newTrigger, toDrafts, triggersProblem, type TriggerDraft } from './TriggersEditor'
import { useApprovalCatalog, useSaveApprovalRule } from './useGovernanceQueries'

const MAX_NAME = 40
const MAX_DESCRIPTION = 300

/** 一条审批规则的行内编辑器。onCancel 放弃（有改动时由调用方确认），onSaved 保存成功后收起。 */
export function ApprovalRuleEditor({
  rule,
  onCancel,
  onSaved,
  onDirtyChange,
}: {
  rule: ApprovalRule | null
  onCancel: () => void
  onSaved: () => void
  onDirtyChange: (dirty: boolean) => void
}) {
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
  // 改动按提交时的写法比（去掉首尾空白、触发条件归一）：只挪了光标、加了个空行不算改过
  const snapshot = JSON.stringify([name.trim(), description.trim(), fromDrafts(triggers), picked])
  const [initial] = useState(snapshot)
  const dirty = snapshot !== initial
  useEffect(() => onDirtyChange(dirty), [dirty, onDirtyChange])
  const problem = triggersProblem(triggers, catalog.data ?? [])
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
          onSaved()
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
        <TriggersEditor catalog={catalog.data ?? []} value={triggers} onChange={setTriggers} />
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
        <Button size="sm" variant="ghost" onClick={onCancel} disabled={save.isPending}>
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
