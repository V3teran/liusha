import { SearchInput } from '@/components/SearchInput'
import { PageHeader } from '@/components/PageHeader'
import { lazy, Suspense, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useBlocker } from 'react-router-dom'
import { keepPreviousData, useQuery, useQueryClient } from '@tanstack/react-query'
import { Check, ChevronsDownUp, Download, FilePlus2, FolderPlus, RefreshCw, Trash2, X } from 'lucide-react'
import {
  createWorkspaceFile,
  deleteWorkspacePath,
  downloadWorkspacePath,
  getWorkspaceFile,
  getWorkspaceTree,
  mkdirWorkspace,
  putWorkspaceFile,
} from '@/api/workspaces'
import { hasAncestor, searchTree } from '@/features/workspace/searchTree'
import { Button } from '@/components/ui/Button'
import { controlClass } from '@/components/ui/control'
import { cn } from '@/lib/utils'
import { FilterBar } from '@/components/FilterBar'
import { FileTree } from '@/features/workspace/FileTree'
import { EmptyState } from '@/components/ui/EmptyState'
import { ApiError, errorText } from '@/api/client'
import { InlineError } from '@/components/ui/InlineError'
import { displayPath } from '@/features/workspace/displayPath'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { confirmAction, confirmDiscard } from '@/components/ui/confirm'
import { toast } from '@/components/ui/toast'

function useGuardDraft(dirty: boolean) {
  const blocker = useBlocker(({ currentLocation, nextLocation }) =>
    dirty && currentLocation.pathname !== nextLocation.pathname,
  )
  useEffect(() => {
    if (blocker.state !== 'blocked') return
    let active = true
    void confirmDiscard().then((discard) => {
      if (!active) return
      if (discard) blocker.proceed()
      else blocker.reset()
    })
    return () => { active = false }
  }, [blocker])

  useEffect(() => {
    if (!dirty) return
    const beforeUnload = (event: BeforeUnloadEvent) => {
      event.preventDefault()
      event.returnValue = true
    }
    window.addEventListener('beforeunload', beforeUnload)
    return () => window.removeEventListener('beforeunload', beforeUnload)
  }, [dirty])
}

// 文件树工具栏的方形图标按钮（28px 热区，图标居中）。
const TOOL_ICON = 'w-7 px-0'

// 编辑器（CodeMirror 核心 + 语言包）独立分包：文件树与列表先渲染，选中文件后才下载编辑器。
const FileEditor = lazy(() =>
  import('@/features/workspace/FileEditor').then((m) => ({ default: m.FileEditor })),
)

/**
 * 工作空间页：各任务在沙箱内的文件（work/out/profile）CRUD。
 * 直接展示整棵工作区文件结构（两级分层：顶层为批次 assignment 分组，其下
 * 任务 task 子目录，最新在前），搜索框过滤路径；
 * 行悬停露下载/删除，工具栏新建文件/目录，文件点开可编辑保存与下载。
 * 二进制文件只读展示元信息；编辑保存以原始字节直传（二进制安全）。
 */
export function WorkspacePage() {
  const qc = useQueryClient()
  const [query, setQuery] = useState('')
  // 折叠的目录分两份记：浏览时的一份、搜索时的一份（为什么分，见 entries）
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set())
  const [collapsedInSearch, setCollapsedInSearch] = useState<Set<string>>(new Set())
  const searching = query.trim() !== ''
  const folded = searching ? collapsedInSearch : collapsed
  const setFolded = searching ? setCollapsedInSearch : setCollapsed

  const treeQuery = useQuery({
    queryKey: ['workspace', 'tree'],
    queryFn: getWorkspaceTree,
    placeholderData: keepPreviousData,
  })
  const allEntries = treeQuery.data?.entries ?? []
  // 连不上的沙盒：树里暂缺它们的文件（不是文件没了），提示里点名，免得当成丢了
  const unreachable = treeQuery.data?.unreachable ?? []

  // 树的可见节点 = 搜索过滤 ∩ 折叠过滤，两种状态下是同一条规则：折起的目录藏起它的下级，箭头与下级一致。
  // 搜索从全部展开开始——别处折起的目录不去藏搜到的条目，否则等于搜索失效：浏览时的折叠搜索不继承，
  // 搜索里折起的只对当前这个词成立（换词即作废），清掉搜索词回到浏览时的样子。此前搜索时无视折叠，
  // 目录的箭头却照常随点击翻转：箭头朝右、下级全在。
  const entries = useMemo(() => {
    const q = query.trim()
    const base = q ? searchTree(allEntries, q.toLowerCase()) : allEntries
    if (folded.size === 0) return base
    return base.filter((e) => !hasAncestor(e.path, folded))
  }, [allEntries, query, folded])

  function changeQuery(q: string) {
    setCollapsedInSearch(new Set())
    setQuery(q)
  }

  function toggleDir(dirPath: string) {
    setFolded((prev) => {
      const next = new Set(prev)
      if (next.has(dirPath)) next.delete(dirPath)
      else next.add(dirPath)
      return next
    })
  }

  function collapseAll() {
    setFolded(new Set(allEntries.filter((e) => e.is_dir).map((e) => e.path)))
  }

  const [selected, setSelected] = useState<string | null>(null)
  const fileQuery = useQuery({
    queryKey: ['workspace', 'file', selected],
    queryFn: () => getWorkspaceFile(selected!),
    enabled: !!selected,
  })
  const [draft, setDraft] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const [creating, setCreating] = useState<'file' | 'dir' | null>(null)
  const [newName, setNewName] = useState('')
  // 新建失败的就地提示（贴在输入框下）：重名时输入保留，改名即清除
  const [createError, setCreateError] = useState('')
  const [createBusy, setCreateBusy] = useState(false)

  const dirty = fileQuery.data ? draft !== null && draft !== fileQuery.data.content : false
  const editing = draft !== null
  useGuardDraft(dirty)
  // 异步操作完成时按当前编辑器判断，不能用请求发起时的选中项和未保存状态。
  const editor = useRef({ selected, dirty })
  useLayoutEffect(() => {
    editor.current = { selected, dirty }
  }, [selected, dirty])

  function refresh() {
    void qc.invalidateQueries({ queryKey: ['workspace'] })
  }

  // 换去看别的文件：编辑器里有没保存的改动先确认丢弃，免得一点树就没了
  async function selectFile(p: string) {
    if (p === editor.current.selected) return
    if (editor.current.dirty && !(await confirmDiscard())) return
    setSelected(p)
    setDraft(null)
  }

  // 保存：捕获发起时的文件与草稿快照。请求期间用户可能切到别的文件或继续输入——
  // 成功后只在「仍是同一文件、草稿未再变动」时清草稿，否则保留新编辑；失败保留草稿供重试。
  async function save() {
    // 只保存读成功、可编辑的文件：没读到原文（或只读到前段）就写，会覆盖掉没见过的内容
    if (!selected || draft === null || saving) return
    if (!fileQuery.data || fileQuery.data.binary || fileQuery.data.truncated) return
    const path = selected
    const snapshot = draft
    setSaving(true)
    try {
      await putWorkspaceFile(path, new TextEncoder().encode(snapshot))
      if (editor.current.selected === path) {
        setDraft((cur) => (cur === snapshot ? null : cur))
      }
      toast.success(`已保存 ${displayPath(path)}`)
      refresh()
    } catch (e) {
      toast.error(`保存失败：${displayPath(path)}（${errorText(e, '服务出错')}），草稿已保留`)
    } finally {
      setSaving(false)
    }
  }

  function openCreate(kind: 'file' | 'dir') {
    setCreating(kind)
    setNewName('')
    setCreateError('')
  }

  function closeCreate() {
    setCreating(null)
    setCreateError('')
  }

  // 新建流统一提交：file 独占创建空文件（建完打开编辑；重名不覆盖，就地提示），dir 建目录（父级自动创建）。
  function commitCreate() {
    const p = newName.trim()
    if (!p || !creating || createBusy) return
    setCreateError('')
    setCreateBusy(true)
    if (creating === 'file') {
      createWorkspaceFile(p, new Uint8Array())
        .then(() => {
          toast.success(`已创建 ${displayPath(p)}`)
          setNewName('')
          closeCreate()
          refresh()
          void selectFile(p)
        })
        .catch((e) => {
          if (e instanceof ApiError && e.status === 409) {
            setCreateError(errorText(e, `${displayPath(p)} 已存在`))
            return
          }
          setCreateError(`创建失败：${errorText(e, '未知错误')}`)
        })
        .finally(() => setCreateBusy(false))
    } else {
      mkdirWorkspace(p)
        .then(() => {
          toast.success(`已创建目录 ${displayPath(p)}`)
          setNewName('')
          closeCreate()
          refresh()
        })
        .catch((e) => setCreateError(`创建失败：${errorText(e, '未知错误')}`))
        .finally(() => setCreateBusy(false))
    }
  }

  async function download(path: string) {
    try {
      await downloadWorkspacePath(path)
      toast.success(`已下载 ${displayPath(path)}`)
    } catch (e) {
      toast.error(`下载失败：${displayPath(path)}（${errorText(e, '服务出错')}）`)
    }
  }

  async function remove(path: string) {
    const ok = await confirmAction({
      title: '删除文件',
      message: `删除 ${displayPath(path)}？目录会连同其中的内容一起删除，不可恢复。`,
      confirmLabel: '确认删除',
      danger: true,
    })
    if (!ok) return
    try {
      await deleteWorkspacePath(path)
      if (editor.current.selected === path) {
        setSelected(null)
        setDraft(null)
      }
      toast.success(`已删除 ${displayPath(path)}`)
      // 只刷新树，不连带文件内容：删掉的正是打开着的文件时，编辑器要等这次渲染才卸载，它的内容查询
      // 此刻还挂着——连带失效会让它去读一个已经没了的文件，换回一个 404。
      void qc.invalidateQueries({ queryKey: ['workspace', 'tree'] })
    } catch (e) {
      toast.error(`删除失败：${displayPath(path)}（${errorText(e, '服务出错')}）`)
    }
  }

  const assignmentCount = allEntries.filter((e) => e.depth === 0 && e.is_dir).length

  return (
    <div className="flex h-full min-h-0 flex-col">
      <PageHeader title="工作空间" />

      <FilterBar
        label="工作区筛选"
        canReset={query !== ''}
        onReset={() => changeQuery('')}
        trailing={
          allEntries.length > 0 ? (
            <span className="whitespace-nowrap text-sm text-text-secondary">
              <span className="font-semibold tabular-nums text-text">{assignmentCount}</span> 个批次工作区
            </span>
          ) : undefined
        }
      >
        <SearchInput
          value={query}
          onChange={changeQuery}
          placeholder="搜索批次、目标、文件…"
          ariaLabel="搜索工作区"
        />
      </FilterBar>

      <div className="min-h-0 flex-1 overflow-y-auto px-6 py-4">
      {unreachable.length > 0 && (
        <p role="note" className="mb-3 rounded-md border border-status-warning/40 px-3 py-2 text-xs text-status-warning">
          连不上沙盒 {unreachable.join('、')}：它们上面的任务文件暂缺在树里（文件没有丢，沙盒恢复后刷新即见）
        </p>
      )}
      {/* 文件树是窄列表，编辑器才是干活的地方：左栏定宽，余下全给右栏 */}
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-[minmax(280px,340px)_minmax(0,1fr)]">
        {/* 文件树 + 新建工具栏 */}
        <div className="flex min-h-0 flex-col rounded-xl border border-border bg-surface p-3">
          <div className="mb-3 flex items-center gap-1 border-b border-border pb-2">
            <Button
              variant="ghost"
              size="xs"
              className={cn(TOOL_ICON, creating === 'file' && 'bg-surface-2 text-text')}
              onClick={() => openCreate('file')}
              title="新建文件"
              aria-label="新建文件"
              aria-pressed={creating === 'file'}
            >
              <FilePlus2 />
            </Button>
            <Button
              variant="ghost"
              size="xs"
              className={cn(TOOL_ICON, creating === 'dir' && 'bg-surface-2 text-text')}
              onClick={() => openCreate('dir')}
              title="新建目录"
              aria-label="新建目录"
              aria-pressed={creating === 'dir'}
            >
              <FolderPlus />
            </Button>
            <Button variant="ghost" size="xs" className={TOOL_ICON} onClick={collapseAll} title="折叠全部" aria-label="折叠全部">
              <ChevronsDownUp />
            </Button>
            <Button variant="ghost" size="xs" className={TOOL_ICON} onClick={() => refresh()} title="刷新" aria-label="刷新">
              <RefreshCw />
            </Button>
          </div>
          {creating && (
            <div className="mb-3 flex items-center gap-1.5">
              <input
                autoFocus
                value={newName}
                onChange={(e) => {
                  setNewName(e.target.value)
                  setCreateError('')
                }}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') commitCreate()
                  if (e.key === 'Escape') closeCreate()
                }}
                placeholder={creating === 'file' ? '新文件路径，如 task/work/poc.py' : '新目录路径，如 task/work'}
                spellCheck={false}
                aria-label="新建路径"
                className={controlClass('sm', 'min-w-0 flex-1 font-mono')}
              />
              <Button size="sm" onClick={commitCreate} disabled={createBusy} aria-label="确认新建" title="确认">
                <Check />
              </Button>
              <Button variant="ghost" size="sm" className="w-8 px-0" onClick={closeCreate} aria-label="取消新建" title="取消">
                <X />
              </Button>
            </div>
          )}
          {creating && createError && <InlineError className="-mt-1.5 mb-3">{createError}</InlineError>}
          {treeQuery.isPending ? (
            <LoadingState />
          ) : treeQuery.isError && allEntries.length === 0 ? (
            <ErrorState message={errorText(treeQuery.error, '加载工作空间失败')} onRetry={() => void treeQuery.refetch()} />
          ) : allEntries.length === 0 ? (
            <EmptyState kind="empty" noun="文件" hint="任务在沙盒中产生和使用的文件会出现在这里。" />
          ) : entries.length === 0 ? (
            <EmptyState kind="no-match" scope="search" noun="文件" />
          ) : (
          <FileTree
            entries={entries}
            selected={selected}
            collapsed={folded}
            onToggleDir={toggleDir}
            onSelect={(p) => void selectFile(p)}
            onDownload={(p) => void download(p)}
            onDelete={(p) => void remove(p)}
          />
          )}
        </div>

        {/* 查看 / 编辑 */}
        <div className="rounded-xl border border-border bg-surface p-3">
          {!selected ? (
            <EmptyState kind="unselected" noun="文件" hint="选择一个文件查看内容。" />
          ) : fileQuery.isLoading ? (
            <LoadingState />
          ) : !fileQuery.data ? (
            // 读取失败不落进编辑器：空白编辑器里输入并保存，会用一份没见过原文的内容覆盖文件
            <ErrorState message={errorText(fileQuery.error, '读取文件失败')} onRetry={() => void fileQuery.refetch()} />
          ) : fileQuery.data.binary ? (
            <div className="space-y-2 p-2">
              <div className="flex items-center justify-between gap-2">
                <div className="flex min-w-0 items-center gap-2">
                  <span className="shrink-0 text-xs text-text-tertiary">二进制</span>
                  <span className="truncate text-sm text-text" title={displayPath(selected)}>{displayPath(selected)}</span>
                  <span className="shrink-0 text-xs text-text-secondary">{fileQuery.data.size} 字节（base64 预览禁用编辑）</span>
                </div>
                <div className="flex shrink-0 items-center gap-2">
                  <Button variant="secondary" size="xs" onClick={() => void download(selected)}>
                    <Download /> 下载
                  </Button>
                  <Button variant="danger" size="xs" onClick={() => void remove(selected)}>
                    <Trash2 /> 删除
                  </Button>
                </div>
              </div>
              <textarea
                readOnly
                aria-label="文件内容预览"
                value={fileQuery.data.content.slice(0, 2000)}
                className="h-72 w-full rounded-lg border border-border bg-surface-2 p-2 font-mono text-xs"
              />
            </div>
          ) : fileQuery.data?.truncated ? (
            <div className="space-y-2">
              <div className="flex items-center justify-between gap-2">
                <span className="truncate text-sm text-text" title={displayPath(selected)}>{displayPath(selected)}</span>
                <div className="flex items-center gap-2">
                  <Button variant="secondary" size="xs" onClick={() => void download(selected)}>
                    <Download /> 下载
                  </Button>
                  <Button variant="danger" size="xs" onClick={() => void remove(selected)}>
                    <Trash2 /> 删除
                  </Button>
                </div>
              </div>
              <p className="text-xs text-text-secondary">文件超过 4MiB，仅载入前段作只读预览——在此保存会用前段覆盖全文、丢失尾部，如需修改请下载后编辑</p>
              <textarea
                aria-label="文件内容预览（只读）"
                value={fileQuery.data?.content ?? ''}
                readOnly
                spellCheck={false}
                className="h-96 w-full rounded-lg border border-border bg-surface-2 p-3 font-mono text-xs leading-5"
              />
            </div>
          ) : (
            <div className="space-y-2">
              <div className="flex items-center justify-between gap-2">
                <span className="truncate text-sm text-text" title={displayPath(selected)}>{displayPath(selected)}</span>
                <div className="flex items-center gap-2">
                  {dirty && <span className="text-xs text-status-warning">未保存</span>}
                  <Button variant="secondary" size="xs" onClick={() => void download(selected)}>
                    <Download /> 下载
                  </Button>
                  <Button size="xs" onClick={() => void save()} disabled={!editing || saving}>
                    {saving ? '保存中…' : '保存'}
                  </Button>
                  <Button variant="danger" size="xs" onClick={() => void remove(selected)}>
                    <Trash2 /> 删除
                  </Button>
                </div>
              </div>
              <div
                aria-label="文件内容编辑器"
                className={cn(
                  'overflow-hidden rounded-lg border border-border bg-surface-2 text-xs',
                  '[&_.cm-editor]:min-h-[384px] [&_.cm-editor]:bg-surface-2 [&_.cm-gutters]:bg-surface-2 [&_.cm-gutters]:border-r-border',
                )}
              >
                <Suspense fallback={<LoadingState label="编辑器加载中…" />}>
                  <FileEditor
                    path={selected}
                    value={draft ?? fileQuery.data?.content ?? ''}
                    onChange={setDraft}
                  />
                </Suspense>
              </div>
            </div>
          )}
        </div>
      </div>
      </div>
    </div>
  )
}
