import { Plus, X } from 'lucide-react'
import type { OperationField, OperationSpec, RuleMatch, RuleTrigger } from '@/api/governance'
import { Button } from '@/components/ui/Button'
import { Select } from '@/components/ui/Select'
import { ToggleChip } from '@/components/ui/ToggleChip'
import { TEXTAREA_CLASS } from '@/components/ui/control'
import { cn } from '@/lib/utils'
import { MATCH_LABEL, toolOptionLabel } from './approvalText'

// 审批规则的触发条件编辑器：满足任意一条触发条件即拦；一条触发条件 = 工具（可任意）+ 参数条件
// （全部满足；不加 = 这个工具的每一次操作）；一个参数条件 = 参数（可任意）+ 匹配方式 + 若干个值
// （任一个相符即满足）。参数有固定取值且匹配方式是「是」时从取值里点选，其余每行写一个值。
// 上限与后端 approval.RuleDraft.Normalize 一致；值的写法（正则写得对不对、取值合不合法）由后端
// 校验，报错原样显示在表单下方。

export const MAX_TRIGGERS = 10
export const MAX_CONDITIONS = 10
export const MAX_VALUES = 30
export const MAX_VALUE_RUNES = 500

export interface ConditionDraft {
  key: string
  /** 空 = 任意参数 */
  field: string
  match: RuleMatch
  /** 值：每行一个 */
  text: string
}

export interface TriggerDraft {
  key: string
  /** 空 = 任意工具 */
  tool: string
  conditions: ConditionDraft[]
}

let seq = 0
const nextKey = () => `d${++seq}`

export function newCondition(): ConditionDraft {
  return { key: nextKey(), field: '', match: 'contains', text: '' }
}

export function newTrigger(): TriggerDraft {
  return { key: nextKey(), tool: '', conditions: [newCondition()] }
}

/** 一个参数条件的值：每行一个，空行不算；除正则外去掉首尾空白（与后端归一同一口径）。 */
export function conditionValues(c: Pick<ConditionDraft, 'match' | 'text'>): string[] {
  const out: string[] = []
  for (const line of c.text.split(/\r?\n/)) {
    const v = c.match === 'regex' ? line : line.trim()
    if (v !== '' && !out.includes(v)) out.push(v)
  }
  return out
}

export function toDrafts(triggers: RuleTrigger[]): TriggerDraft[] {
  return triggers.map((t) => ({
    key: nextKey(),
    tool: t.tool ?? '',
    conditions: (t.conditions ?? []).map((c) => ({ key: nextKey(), field: c.field ?? '', match: c.match, text: c.values.join('\n') })),
  }))
}

export function fromDrafts(drafts: TriggerDraft[]): RuleTrigger[] {
  return drafts.map((t) => {
    const trigger: RuleTrigger = {}
    if (t.tool) trigger.tool = t.tool
    if (t.conditions.length > 0) {
      trigger.conditions = t.conditions.map((c) => ({
        ...(c.field ? { field: c.field } : {}),
        match: c.match,
        values: conditionValues(c),
      }))
    }
    return trigger
  })
}

/** 写到能提交的程度：至少一条触发条件，每个参数条件都有值、值的个数与长度在上限内。 */
export function triggersProblem(drafts: TriggerDraft[]): string | null {
  if (drafts.length === 0) return '至少写一条触发条件'
  for (const [i, t] of drafts.entries()) {
    for (const [j, c] of t.conditions.entries()) {
      const values = conditionValues(c)
      const where = `第 ${i + 1} 条触发条件的第 ${j + 1} 个参数条件`
      if (values.length === 0) return `${where}还没有值`
      if (values.length > MAX_VALUES) return `${where}的值至多 ${MAX_VALUES} 个`
      if (values.some((v) => [...v].length > MAX_VALUE_RUNES)) return `${where}有值超过 ${MAX_VALUE_RUNES} 字`
    }
  }
  return null
}

function fieldOf(catalog: OperationSpec[], tool: string, field: string): OperationField | undefined {
  return catalog.find((s) => s.tool === tool)?.fields.find((f) => f.name === field)
}

/** 点选模式：参数有固定取值，且匹配方式是「是」。 */
function pickable(f: OperationField | undefined, match: RuleMatch): f is OperationField & { values: string[] } {
  return match === 'is' && !!f?.values && f.values.length > 0
}

/** 进入点选模式时只留取值里有的值（换成取值的写法），其余模式原样保留。 */
function settle(c: ConditionDraft, f: OperationField | undefined): ConditionDraft {
  if (!pickable(f, c.match)) return c
  const kept = conditionValues(c)
    .map((v) => f.values.find((x) => x.toLowerCase() === v.toLowerCase()))
    .filter((v): v is string => !!v)
  return { ...c, text: [...new Set(kept)].join('\n') }
}

const VALUE_HINT: Record<RuleMatch, string> = {
  is: '每行一个值，不分大小写；写几个就是其中任一个',
  contains: '每行一段文字，不分大小写；写几段就是含有其中任一段',
  regex: '每行一个正则，区分大小写（开头写 (?i) 即不分）；写几个就是匹配其中任一个',
}

export function TriggersEditor({
  catalog,
  value,
  onChange,
}: {
  catalog: OperationSpec[]
  value: TriggerDraft[]
  onChange: (next: TriggerDraft[]) => void
}) {
  const setTrigger = (key: string, patch: (t: TriggerDraft) => TriggerDraft) =>
    onChange(value.map((t) => (t.key === key ? patch(t) : t)))

  return (
    <div className="flex flex-col gap-2">
      {value.map((t, i) => (
        <div key={t.key} className="flex flex-col gap-2">
          {i > 0 && <span className="text-xs font-medium text-text-tertiary">或</span>}
          <TriggerBlock
            index={i}
            catalog={catalog}
            trigger={t}
            removable={value.length > 1}
            onChange={(next) => setTrigger(t.key, () => next)}
            onRemove={() => onChange(value.filter((x) => x.key !== t.key))}
          />
        </div>
      ))}
      {value.length < MAX_TRIGGERS && (
        <Button size="xs" variant="ghost" className="self-start" onClick={() => onChange([...value, newTrigger()])}>
          <Plus />
          再加一条触发条件
        </Button>
      )}
    </div>
  )
}

function TriggerBlock({
  index,
  catalog,
  trigger: t,
  removable,
  onChange,
  onRemove,
}: {
  index: number
  catalog: OperationSpec[]
  trigger: TriggerDraft
  removable: boolean
  onChange: (next: TriggerDraft) => void
  onRemove: () => void
}) {
  const n = index + 1
  const spec = catalog.find((s) => s.tool === t.tool)
  // 换工具：新工具没有的参数退回任意参数，再按新参数整理一遍值
  const setTool = (tool: string) => {
    const nextSpec = catalog.find((s) => s.tool === tool)
    onChange({
      ...t,
      tool,
      conditions: t.conditions.map((c) => {
        const field = nextSpec?.fields.some((f) => f.name === c.field) ? c.field : ''
        return settle({ ...c, field }, fieldOf(catalog, tool, field))
      }),
    })
  }
  const setCondition = (key: string, patch: Partial<ConditionDraft>) =>
    onChange({
      ...t,
      conditions: t.conditions.map((c) => (c.key === key ? settle({ ...c, ...patch }, fieldOf(catalog, t.tool, patch.field ?? c.field)) : c)),
    })

  return (
    <div role="group" aria-label={`触发条件 ${n}`} className="flex flex-col gap-2 rounded-lg border border-border bg-surface-2/50 p-3">
      <div className="flex items-center gap-2">
        <span className="text-xs text-text-secondary">工具</span>
        <Select size="sm" aria-label={`触发条件 ${n} 的工具`} className="w-56" value={t.tool} onChange={(e) => setTool(e.target.value)}>
          <option value="">任意工具</option>
          {catalog.map((s) => (
            <option key={s.tool} value={s.tool}>
              {toolOptionLabel(s.tool)}
            </option>
          ))}
        </Select>
        {removable && (
          <Button size="xs" variant="ghost" className="ml-auto" aria-label={`删掉触发条件 ${n}`} onClick={onRemove}>
            <X />
          </Button>
        )}
      </div>

      {t.conditions.map((c, j) => (
        <ConditionRow
          key={c.key}
          label={`触发条件 ${n} 的参数条件 ${j + 1}`}
          first={j === 0}
          spec={spec}
          condition={c}
          onChange={(patch) => setCondition(c.key, patch)}
          onRemove={() => onChange({ ...t, conditions: t.conditions.filter((x) => x.key !== c.key) })}
        />
      ))}

      {t.conditions.length === 0 && (
        <p className="text-xs text-status-warning">没有参数条件：{t.tool || '任意工具'}的每一次操作都要先问你。</p>
      )}
      {t.conditions.length < MAX_CONDITIONS && (
        <Button
          size="xs"
          variant="ghost"
          className="self-start"
          onClick={() => onChange({ ...t, conditions: [...t.conditions, newCondition()] })}
        >
          <Plus />
          加一个参数条件
        </Button>
      )}
    </div>
  )
}

function ConditionRow({
  label,
  first,
  spec,
  condition: c,
  onChange,
  onRemove,
}: {
  label: string
  first: boolean
  /** 选中的工具；任意工具时没有，只能写任意参数 */
  spec?: OperationSpec
  condition: ConditionDraft
  onChange: (patch: Partial<ConditionDraft>) => void
  onRemove: () => void
}) {
  const field = spec?.fields.find((f) => f.name === c.field)
  const picked = conditionValues(c)
  const togglePick = (v: string) => {
    const on = picked.some((p) => p.toLowerCase() === v.toLowerCase())
    const next = on ? picked.filter((p) => p.toLowerCase() !== v.toLowerCase()) : [...picked, v]
    onChange({ text: next.join('\n') })
  }
  return (
    <div role="group" aria-label={label} className="flex flex-col gap-1.5 rounded-md border border-border bg-surface p-2.5">
      <div className="flex flex-wrap items-center gap-2">
        <span className="w-4 text-xs text-text-tertiary">{first ? '当' : '且'}</span>
        <Select
          size="sm"
          aria-label="参数"
          className="w-44"
          value={c.field}
          disabled={!spec}
          title={spec ? undefined : '任意工具只能对任意参数写条件'}
          onChange={(e) => onChange({ field: e.target.value })}
        >
          <option value="">任意参数</option>
          {spec?.fields.map((f) => (
            <option key={f.name} value={f.name}>
              {f.name}
            </option>
          ))}
        </Select>
        <Select size="sm" aria-label="匹配方式" className="w-28" value={c.match} onChange={(e) => onChange({ match: e.target.value as RuleMatch })}>
          {(['is', 'contains', 'regex'] as const).map((m) => (
            <option key={m} value={m}>
              {m === 'regex' ? '正则' : MATCH_LABEL[m]}
            </option>
          ))}
        </Select>
        <Button size="xs" variant="ghost" className="ml-auto" aria-label={`删掉${label}`} onClick={onRemove}>
          <X />
        </Button>
      </div>
      {field?.description && <p className="text-xs text-text-tertiary">{field.name}：{field.description}</p>}
      {pickable(field, c.match) ? (
        <div className="flex flex-wrap gap-1.5" role="group" aria-label="值">
          {field.values.map((v) => (
            <ToggleChip key={v} mono pressed={picked.some((p) => p.toLowerCase() === v.toLowerCase())} onClick={() => togglePick(v)}>
              {v}
            </ToggleChip>
          ))}
        </div>
      ) : (
        <>
          <textarea
            aria-label="值"
            className={cn(TEXTAREA_CLASS, 'font-mono text-xs')}
            rows={Math.min(Math.max(picked.length, 1) + 1, 6)}
            value={c.text}
            spellCheck={false}
            placeholder={c.match === 'regex' ? '例如：\\brm\\s+-rf\\s+/' : c.match === 'contains' ? '例如：DROP TABLE' : '例如：DELETE'}
            onChange={(e) => onChange({ text: e.target.value })}
          />
          <p className="text-xs text-text-tertiary">{VALUE_HINT[c.match]}</p>
        </>
      )}
    </div>
  )
}
