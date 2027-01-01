import type { WorkspaceEntry } from '@/api/workspaces'

/** 只查路径中的祖先目录，不遍历所有折叠目录；尾斜杠属于目录自身。 */
export function hasAncestor(path: string, dirs: ReadonlySet<string>): boolean {
  for (let i = path.indexOf('/'); i !== -1 && i < path.length - 1; i = path.indexOf('/', i + 1)) {
    if (dirs.has(path.slice(0, i + 1))) return true
  }
  return false
}

/**
 * 树搜索：路径或显示名（批次标题、任务目标）包含关键词即命中。命中的目录连同其下全部内容
 * 一起保留（搜任务目标要看到这个任务的文件），命中项的祖先目录也保留（树要连得上）。
 */
export function searchTree(entries: WorkspaceEntry[], q: string): WorkspaceEntry[] {
  const hitDirs = new Set<string>()
  const keep = new Set<string>()
  for (const e of entries) {
    if (!(e.path.toLowerCase().includes(q) || (e.label ?? '').toLowerCase().includes(q))) continue
    keep.add(e.path)
    if (e.is_dir) hitDirs.add(e.path)
    const segs = e.path.replace(/\/$/, '').split('/')
    for (let i = 1; i < segs.length; i++) keep.add(segs.slice(0, i).join('/') + '/')
  }
  return entries.filter((e) => keep.has(e.path) || hasAncestor(e.path, hitDirs))
}
