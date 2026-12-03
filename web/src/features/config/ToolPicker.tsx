import { useMemo } from 'react'
import type { ToolAvailability } from '@/api/types'
import { categoryLabel, unavailable, UNAVAILABLE_HINT, UNAVAILABLE_LABEL } from '@/features/tools/toolMeta'
import type { SetDraft } from '@/lib/override'
import { ToggleChip } from '@/components/ui/ToggleChip'

// 名单多选器：按 category 分组（桶内按 name 字典序）渲染可勾选的标签。
// 候选只要求「白名单键 + 分组 + 说明」最小结构——工具与技能都天然满足。
//
// 「全部（含以后新增）」是独立开关而非全选按钮：全部模式下取消某项 = 全部减此项，
// 以后新增的项仍自动生效；关闭开关则保留当前勾选，成为只含这些项的显式名单。
export interface PickerCandidate {
  name: string
  category: string
  category_name?: string // 分类显示名（工具有；技能没有，展示分类码）
  description: string
  availability?: ToolAvailability | null // 工具的可用性（工具有；不是 available 即运行时不可用）
}

interface ToolPickerProps {
  catalog: PickerCandidate[]
  draft: SetDraft
  onToggle: (name: string) => void
  onToggleAll?: () => void // 未提供则不渲染「全部」开关
  emptyHint: string
}

export function ToolPicker({ catalog, draft, onToggle, onToggleAll, emptyHint }: ToolPickerProps) {
  const byCategory = useMemo(() => {
    const byCat = new Map<string, PickerCandidate[]>()
    for (const t of catalog) {
      const cat = t.category || '未分类'
      const bucket = byCat.get(cat) ?? []
      bucket.push(t)
      byCat.set(cat, bucket)
    }
    return [...byCat.entries()]
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([cat, tools]) => [cat, [...tools].sort((a, b) => a.name.localeCompare(b.name))] as const)
  }, [catalog])

  // 勾选了、但已不在目录中的项（引用的工具或技能已下线）：运行期不生效，单独列出供移除。
  const stale = useMemo(
    () => draft.checked.filter((n) => !catalog.some((t) => t.name === n)),
    [draft.checked, catalog],
  )

  if (byCategory.length === 0 && stale.length === 0) {
    return <p className="text-sm text-text-secondary">{emptyHint}</p>
  }

  const checkedCount = draft.checked.filter((n) => catalog.some((t) => t.name === n)).length
  // 已允许但当前不可用（沙盒没装、没接入搜索服务）：名单照常保存，运行时用不上，条件满足后自动生效。
  const allowedMissing = catalog.filter((t) => unavailable(t) && draft.checked.includes(t.name)).length

  // 结构：头部（计数 + 全部开关）+ 列表。列表随内容长高、由所在抽屉体滚动；头部吸附在抽屉体
  // 顶端（-top-4 抵消抽屉体的上内边距），滚到哪里都能看到计数与「全部」开关。
  return (
    <div className="flex flex-col rounded-md border border-border bg-background">
      <div className="sticky -top-4 z-10 flex h-9 flex-shrink-0 items-center justify-between rounded-t-md border-b border-border bg-background px-3">
        <span className="text-xs text-text-tertiary">
          已选 {checkedCount} / {catalog.length}
        </span>
        {onToggleAll && (
          <label className="flex cursor-pointer items-center gap-2 text-xs text-text-secondary">
            <input type="checkbox" checked={draft.all} onChange={onToggleAll} />
            全部（含以后新增）
          </label>
        )}
      </div>
      <div className="space-y-3 p-3">
        {allowedMissing > 0 && (
          <p className="text-xs text-status-warning">
            {allowedMissing} 个已允许的工具当前不可用，运行时用不上
          </p>
        )}
        {stale.length > 0 && (
          <div>
            <p className="mb-1 text-xs text-status-warning">已下线，点击移除</p>
            <div className="flex flex-wrap gap-2">
              {stale.map((name) => (
                <button
                  key={name}
                  type="button"
                  aria-pressed
                  onClick={() => onToggle(name)}
                  className="rounded-md border border-status-warning/60 px-2 py-1 font-mono text-xs text-status-warning line-through"
                >
                  {name}
                </button>
              ))}
            </div>
          </div>
        )}
        {byCategory.map(([cat, tools]) => (
          <div key={cat}>
            <p className="mb-1 font-mono text-xs uppercase tracking-wide text-text-secondary">{categoryLabel(tools[0])}</p>
            <div className="flex flex-wrap gap-2">
              {tools.map((t) => {
                const active = draft.checked.includes(t.name)
                const missing = unavailable(t)
                return (
                  <ToggleChip
                    key={t.name}
                    mono
                    pressed={active}
                    title={missing ? `${t.description}（${UNAVAILABLE_HINT[missing]}，运行时不可用）` : t.description}
                    aria-label={missing ? `${t.name} · ${UNAVAILABLE_LABEL[missing]}` : undefined}
                    onClick={() => onToggle(t.name)}
                  >
                    {t.name}
                    {missing && <span className="ml-1 font-sans text-status-warning">· {UNAVAILABLE_LABEL[missing]}</span>}
                  </ToggleChip>
                )
              })}
            </div>
          </div>
        ))}
      </div>
    </div>
  )
}
