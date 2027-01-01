import { useId, useMemo, useState } from 'react'
import { Check, Search } from 'lucide-react'
import { errorText } from '@/api/client'
import { Button } from '@/components/ui/Button'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { kindProfile } from '@/features/exploration/kindTheme'
import { useTaskGraph } from '@/features/exploration/useExplorationQueries'
import { useTaskDetail } from '@/features/tasks/useTaskQueries'
import { filterNodes, MAX_REFS, pickableNodes, workItemKindLabel, type PickableNode } from './workItem'

interface Props {
  taskId: string
  /** 已经选中的工作项编号 */
  selected: readonly string[]
  onToggle: (node: PickableNode) => void
  onDone: () => void
}

/**
 * 引用选择器：列出这个任务探索图上的工作项，最新的在前，可按标题搜。点一行选中或取消，
 * 选中的随消息一起发出。任务在跑时图跟着刷新，刚做完的事立刻能引用。
 */
export function WorkItemPicker({ taskId, selected, onToggle, onDone }: Props) {
  const [keyword, setKeyword] = useState('')
  const searchId = useId()
  const task = useTaskDetail(taskId).data
  const graph = useTaskGraph(taskId, task?.status === 'active' && !task.paused)
  const nodes = useMemo(() => pickableNodes(graph.data?.nodes ?? []), [graph.data])
  const shown = useMemo(() => filterNodes(nodes, keyword), [nodes, keyword])
  const chosen = new Set(selected)

  return (
    <div
      role="group"
      aria-label="选择引用的工作项"
      className="border-t border-border px-3 py-2"
      onKeyDown={(e) => {
        if (e.key !== 'Escape') return
        e.stopPropagation()
        onDone()
      }}
    >
      <div className="flex items-center gap-2">
        <Search aria-hidden className="h-4 w-4 flex-shrink-0 text-text-tertiary" />
        <input
          id={searchId}
          autoFocus
          value={keyword}
          onChange={(e) => setKeyword(e.target.value)}
          placeholder="搜索这个任务的工作项…"
          aria-label="搜索工作项"
          className="min-w-0 flex-1 bg-transparent text-sm text-text outline-none placeholder:text-text-tertiary"
        />
        <span className="flex-shrink-0 text-xs text-text-tertiary tabular-nums">已选 {selected.length}/{MAX_REFS}</span>
        <Button size="xs" onClick={onDone}>完成</Button>
      </div>
      {graph.isPending ? (
        <LoadingState className="py-6" />
      ) : graph.isError ? (
        <ErrorState className="py-2" title="探索图加载失败" message={errorText(graph.error, '请稍后重试')} onRetry={() => void graph.refetch()} />
      ) : shown.length === 0 ? (
        <p className="py-3 text-center text-xs text-text-tertiary">{nodes.length === 0 ? '这个任务的探索图上还没有可引用的工作项' : '没有匹配的工作项'}</p>
      ) : (
        <ul className="mt-2 max-h-64 overflow-y-auto">
          {shown.map((node) => {
            // 假设在图上是观察节点：图标与颜色跟观察走
            const profile = kindProfile(node.kind === 'hypothesis' ? 'observation' : node.kind)
            const Icon = profile.icon
            const checked = chosen.has(node.id)
            const full = !checked && selected.length >= MAX_REFS
            return (
              <li key={node.id}>
                <button
                  type="button"
                  aria-pressed={checked}
                  disabled={full}
                  title={full ? `一条消息至多引用 ${MAX_REFS} 个工作项` : node.title}
                  onClick={() => onToggle(node)}
                  className="flex w-full items-start gap-2 rounded-md px-2 py-1.5 text-left hover:bg-surface-2 disabled:cursor-not-allowed disabled:opacity-50"
                >
                  <span
                    aria-hidden
                    className={`mt-0.5 flex h-4 w-4 flex-shrink-0 items-center justify-center rounded border ${
                      checked ? 'border-accent bg-accent text-white' : 'border-border'
                    }`}
                  >
                    {checked && <Check className="h-3 w-3" />}
                  </span>
                  <Icon aria-hidden className="mt-0.5 h-4 w-4 flex-shrink-0" style={{ color: profile.accent }} />
                  <span className="min-w-0">
                    <span className="line-clamp-2 block text-sm text-text [overflow-wrap:anywhere]">{node.title}</span>
                    <span className="block truncate text-xs text-text-tertiary">
                      {workItemKindLabel(node.kind)}
                      {node.note && ` · ${node.note}`}
                    </span>
                  </span>
                </button>
              </li>
            )
          })}
        </ul>
      )}
    </div>
  )
}
