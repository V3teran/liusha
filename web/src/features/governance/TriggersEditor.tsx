import { Plus, X } from 'lucide-react'
import type { OperationSpec, RuleMatch, RuleTrigger } from '@/api/governance'
import { Button } from '@/components/ui/Button'
import { Select } from '@/components/ui/Select'
import { TEXTAREA_CLASS, controlClass } from '@/components/ui/control'
import { cn } from '@/lib/utils'
import { MATCH_LABEL } from './approvalText'

// 审批规则的触发条件编辑器：满足任意一条触发条件即拦；一条触发条件 = 工具（空 = 任意工具）+ 参数
// 条件（全部满足；不加 = 这个工具的每一次操作）；一个参数条件 = 参数（空 = 任意参数）+ 匹配方式 +
// 若干个值（每行一个，任一个相符即满足）。工具与参数由人照工具名、参数名填写；填的名字对照工具
// 目录即时检查，值的写法（正则、取值）由后端 approval.RuleDraft.Normalize 校验，报错显示在表单下方。

export const MAX_TRIGGERS = 10
export const MAX_CONDITIONS = 10
export const MAX_VALUES = 30
export const MAX_VALUE_RUNES = 500

/** 新触发条件的缺省写法：要先问人的几乎都是命令。 */
const DEFAULT_TOOL = 'command_run'
const DEFAULT_FIELD = 'command'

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

function newCondition(field = ''): ConditionDraft {
  return { key: nextKey(), field, match: 'contains', text: '' }
}

/** 只有一个参数的工具，新参数条件直接写那个参数（command_run 即 command）。 */
function onlyField(catalog: OperationSpec[], tool: string): string {
  const fields = catalog.find((s) => s.tool === tool)?.fields ?? []
  return fields.length === 1 ? fields[0].name : ''
}

export function newTrigger(): TriggerDraft {
  return { key: nextKey(), tool: DEFAULT_TOOL, conditions: [newCondition(DEFAULT_FIELD)] }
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
    const tool = t.tool.trim()
    if (tool) trigger.tool = tool
    if (t.conditions.length > 0) {
      trigger.conditions = t.conditions.map((c) => ({
        ...(c.field.trim() ? { field: c.field.trim() } : {}),
        match: c.match,
        values: conditionValues(c),
      }))
    }
    return trigger
  })
}

/**
 * 写到能提交的程度：至少一条触发条件；工具与参数是工具目录里有的（目录还没取到时不查）；每个参数
 * 条件都有值、值的个数与长度在上限内。
 */
export function triggersProblem(drafts: TriggerDraft[], catalog: OperationSpec[]): string | null {
  if (drafts.length === 0) return '至少一条触发条件'
  for (const [i, t] of drafts.entries()) {
    const tool = t.tool.trim()
    const spec = catalog.find((s) => s.tool === tool)
    if (tool && catalog.length > 0 && !spec) return `触发条件 ${i + 1}：没有工具 ${tool}`
    for (const [j, c] of t.conditions.entries()) {
      const where = `触发条件 ${i + 1} 的参数条件 ${j + 1}`
      const field = c.field.trim()
      if (field && !tool) return `${where}：任意工具只能写任意参数`
      if (field && spec && !spec.fields.some((f) => f.name === field)) return `${where}：${tool} 没有参数 ${field}`
      const values = conditionValues(c)
      if (values.length === 0) return `${where} 缺少值`
      if (values.length > MAX_VALUES) return `${where} 至多 ${MAX_VALUES} 个值`
      if (values.some((v) => [...v].length > MAX_VALUE_RUNES)) return `${where} 有值超过 ${MAX_VALUE_RUNES} 字`
    }
  }
  return null
}

const VALUE_HINT: Record<RuleMatch, string> = {
  is: '每行一个，任一相符即可，不分大小写',
  contains: '每行一段，含任一段即可，不分大小写',
  regex: '每行一个，任一匹配即可，区分大小写（(?i) 忽略）',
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
  const setTrigger = (key: string, next: TriggerDraft) => onChange(value.map((t) => (t.key === key ? next : t)))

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
            onChange={(next) => setTrigger(t.key, next)}
            onRemove={() => onChange(value.filter((x) => x.key !== t.key))}
          />
        </div>
      ))}
      {value.length < MAX_TRIGGERS && (
        <Button size="xs" variant="ghost" className="self-start" onClick={() => onChange([...value, newTrigger()])}>
          <Plus />
          加触发条件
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
  const spec = catalog.find((s) => s.tool === t.tool.trim())
  const setCondition = (key: string, patch: Partial<ConditionDraft>) =>
    onChange({ ...t, conditions: t.conditions.map((c) => (c.key === key ? { ...c, ...patch } : c)) })

  return (
    <div role="group" aria-label={`触发条件 ${n}`} className="flex flex-col gap-2 rounded-lg border border-border bg-surface-2/50 p-3">
      <div className="flex items-center gap-2">
        <span className="text-xs text-text-secondary">工具</span>
        <input
          aria-label={`触发条件 ${n} 的工具`}
          className={controlClass('sm', 'w-56 font-mono')}
          value={t.tool}
          spellCheck={false}
          placeholder="任意工具"
          onChange={(e) => onChange({ ...t, tool: e.target.value })}
        />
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
        <p className="text-xs text-status-warning">{t.tool.trim() || '任意工具'} 的每次操作都会被拦</p>
      )}
      {t.conditions.length < MAX_CONDITIONS && (
        <Button
          size="xs"
          variant="ghost"
          className="self-start"
          onClick={() => onChange({ ...t, conditions: [...t.conditions, newCondition(onlyField(catalog, t.tool.trim()))] })}
        >
          <Plus />
          加参数条件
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
  /** 填的工具在目录里时有：参数的说明取自它 */
  spec?: OperationSpec
  condition: ConditionDraft
  onChange: (patch: Partial<ConditionDraft>) => void
  onRemove: () => void
}) {
  const field = spec?.fields.find((f) => f.name === c.field.trim())
  const values = conditionValues(c)
  return (
    <div role="group" aria-label={label} className="flex flex-col gap-1.5 rounded-md border border-border bg-surface p-2.5">
      <div className="flex flex-wrap items-center gap-2">
        <span className="w-4 text-xs text-text-tertiary">{first ? '当' : '且'}</span>
        <input
          aria-label="参数"
          className={controlClass('sm', 'w-44 font-mono')}
          value={c.field}
          spellCheck={false}
          placeholder="任意参数"
          title={field?.description}
          onChange={(e) => onChange({ field: e.target.value })}
        />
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
      <textarea
        aria-label="值"
        className={cn(TEXTAREA_CLASS, 'font-mono text-xs')}
        rows={Math.min(Math.max(values.length, 1) + 1, 6)}
        value={c.text}
        spellCheck={false}
        placeholder={c.match === 'regex' ? '如：\\brm\\s+-rf\\s+/' : c.match === 'contains' ? '如：DROP TABLE' : '如：reboot'}
        onChange={(e) => onChange({ text: e.target.value })}
      />
      <p className="text-xs text-text-tertiary">{VALUE_HINT[c.match]}</p>
    </div>
  )
}
