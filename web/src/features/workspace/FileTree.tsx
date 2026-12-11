import { ChevronDown, ChevronRight, Download, Trash2 } from 'lucide-react'
import type { WorkspaceEntry } from '@/api/workspaces'
import { cn } from '@/lib/utils'
import { displayPath } from './displayPath'

/** 扁平文件树：服务端排序（顶层批次目录最新在前，组内目录前、路径序），
 * 深度即缩进（批次 → 任务 → out）。目录为弱化行，文件行可选中；行悬停露下载/删除。 */
export function FileTree({
  entries,
  selected,
  collapsed,
  onToggleDir,
  onSelect,
  onDownload,
  onDelete,
}: {
  entries: WorkspaceEntry[]
  selected: string | null
  collapsed: Set<string>
  onToggleDir: (dirPath: string) => void
  onSelect: (path: string) => void
  onDownload: (path: string) => void
  onDelete: (path: string) => void
}) {
  /** 目录条目展示名：批次/任务层用接口给的显示名（批次标题 / 任务目标，截 36 字），
   * 其余用末段名——每个目录只展示自己的名字，不叠角色前缀。 */
  function dirDisplayName(e: WorkspaceEntry): string {
    const segs = e.path.replace(/\/$/, '').split('/')
    if (e.label) return e.label.length > 36 ? e.label.slice(0, 36) + '…' : e.label
    return segs[segs.length - 1]
  }

  /** 行悬停 title：与展示名同一套语义的全名（不截断、无 UUID 前缀）——
   * 原始路径对人无意义，删除确认框里仍有完整原始路径兜底。 */
  function rowTitle(e: WorkspaceEntry): string {
    return e.label || displayPath(e.path)
  }

  return (
    <ul className="min-h-0 flex-1 space-y-0.5 overflow-y-auto text-sm">
      {entries.map((e) => {
        const depth = e.path.split('/').length - (e.is_dir ? 1 : 0)
        // 目录路径带尾斜杠：pop() 会取到空串回退成整条父链——必须先剥尾斜杠再取末段
        const base = e.path.replace(/\/$/, '').split('/').pop() || e.path
        const isCollapsedDir = e.is_dir && collapsed.has(e.path)
        return (
          <li key={e.path} className="hover-reveal-scope">
            <div
              style={{ paddingLeft: `${depth * 22 + 8}px` }}
              className={cn(
                'flex items-center gap-1.5 rounded-lg py-1 hover:bg-surface-2',
                !e.is_dir && selected === e.path && 'bg-surface-2 text-text',
                e.is_dir && 'text-text-secondary',
              )}
            >
              {/* 主操作（展开目录 / 打开文件）是一个原生按钮：键盘可聚焦、Enter 与空格可激活；
                  下载、删除是它的同级控件，不嵌套在里面 */}
              <button
                type="button"
                aria-expanded={e.is_dir ? !isCollapsedDir : undefined}
                aria-current={!e.is_dir && selected === e.path ? 'true' : undefined}
                onClick={() => (e.is_dir ? onToggleDir(e.path) : onSelect(e.path))}
                className="flex min-w-0 flex-1 cursor-pointer items-center gap-1.5 rounded text-left focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
              >
                {e.is_dir ? (
                  isCollapsedDir ? (
                    <ChevronRight aria-hidden className="h-3.5 w-3.5 flex-shrink-0 opacity-60" />
                  ) : (
                    <ChevronDown aria-hidden className="h-3.5 w-3.5 flex-shrink-0 opacity-60" />
                  )
                ) : (
                  <span className="w-3.5 flex-shrink-0" />
                )}
                <span className="min-w-0 flex-1 truncate font-mono text-xs" title={rowTitle(e)}>
                  {e.is_dir && e.path.replace(/\/$/, '').split('/').length <= 2
                    ? dirDisplayName(e)
                    : base}
                </span>
              </button>
              {/* 两个钮各 24×24 命中区（WCAG 2.5.8）：原来是 14px 的裸图标紧挨着，下载与删除容易点错 */}
              <span className="hover-reveal flex flex-shrink-0 items-center">
                <button
                  type="button"
                  aria-label={`下载 ${rowTitle(e)}`}
                  title={`下载${e.is_dir ? '（zip）' : ''}`}
                  onClick={(ev) => {
                    ev.stopPropagation()
                    onDownload(e.path)
                  }}
                  className="flex h-6 w-6 items-center justify-center rounded-md text-text-secondary hover:bg-surface-3 hover:text-text"
                >
                  <Download className="h-3.5 w-3.5" />
                </button>
                <button
                  type="button"
                  aria-label={`删除 ${rowTitle(e)}`}
                  title="删除"
                  onClick={(ev) => {
                    ev.stopPropagation()
                    onDelete(e.path)
                  }}
                  className="flex h-6 w-6 items-center justify-center rounded-md text-text-secondary hover:bg-status-error/10 hover:text-status-error"
                >
                  <Trash2 className="h-3.5 w-3.5" />
                </button>
              </span>
            </div>
          </li>
        )
      })}
    </ul>
  )
}
