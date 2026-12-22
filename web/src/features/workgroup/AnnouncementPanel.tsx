import { useEffect, useId, useRef, useState } from 'react'
import { History, Pencil, Plus, Trash2, X } from 'lucide-react'
import { ApiError, errorText } from '@/api/client'
import type { Announcement, Workgroup } from '@/api/workgroup'
import { Button } from '@/components/ui/Button'
import { confirmAction } from '@/components/ui/confirm'
import { INPUT_CLASS } from '@/components/ui/control'
import { ErrorState } from '@/components/ui/ErrorState'
import { InlineError } from '@/components/ui/InlineError'
import { LoadingState } from '@/components/ui/LoadingState'
import { fullTime } from '@/lib/format'
import { announcementItems, announcementText } from './announcement'
import { useAnnouncementChange, useAnnouncementHistory } from './useWorkgroupQueries'

// 与服务端同一个上限：公告全部条目合起来至多 4000 字。
const MAX_ANNOUNCEMENT_RUNES = 4000

/** 公告正文：只有一条就照一段话排，多条排成带编号的清单——条与条分得开。 */
function Body({ content }: { content: string }) {
  const items = announcementItems(content)
  if (items.length < 2) return <p className="whitespace-pre-wrap text-sm leading-relaxed text-text">{items[0] ?? ''}</p>
  return (
    <ol aria-label="公告分条" className="list-decimal space-y-1 pl-5 text-sm leading-relaxed text-text marker:text-text-tertiary">
      {items.map((item, i) => (
        <li key={i} className="[overflow-wrap:anywhere]">{item}</li>
      ))}
    </ol>
  )
}

function Version({ entry }: { entry: Announcement }) {
  return (
    <article className="space-y-2 [overflow-wrap:anywhere]">
      <div className="flex flex-wrap gap-x-2 text-xs text-text-secondary">
        <span>第 {entry.version} 版</span>
        <span>{entry.actor}</span>
        <time dateTime={entry.created_at}>{fullTime(entry.created_at)}</time>
      </div>
      {entry.deleted ? <p className="text-sm text-text-secondary">已删除公告</p> : <Body content={entry.content} />}
    </article>
  )
}

function HistoryList({ id }: { id: string }) {
  const history = useAnnouncementHistory(id)
  if (history.isPending) return <LoadingState />
  if (history.isError) return (
    <ErrorState title="历史版本加载失败" message={errorText(history.error, '请稍后重试')} onRetry={() => void history.refetch()} />
  )
  return (
    <ol className="divide-y divide-border">
      {history.data.items.map((entry) => (
        <li key={entry.version} className="py-4"><Version entry={entry} /></li>
      ))}
    </ol>
  )
}

// 一份公告草稿：分条的正文，加上它依据的版本。版本与草稿一起固定：即使后台更新了，未确认的编辑也不能
// 带着新版本覆盖别人的改动。
interface Draft {
  items: string[]
  version: number
}

const removeItem =
  'inline-flex h-8 w-8 flex-none items-center justify-center rounded-md text-text-tertiary transition-colors hover:bg-surface-2 hover:text-status-error disabled:opacity-50'

export function AnnouncementPanel({ id, group }: { id: string; group: Workgroup }) {
  const field = useId()
  const [history, setHistory] = useState(false)
  const [draft, setDraft] = useState<Draft | null>(null)
  // 刚打开编辑器、加了一条、删了一条之后，焦点该落到哪一条：由下面的作用落到那个输入框上
  const itemRefs = useRef<(HTMLInputElement | null)[]>([])
  const focusAt = useRef<number | null>(null)
  const editing = draft !== null
  const itemCount = draft?.items.length
  useEffect(() => {
    if (!editing) return
    const at = focusAt.current
    focusAt.current = null
    itemRefs.current[at ?? 0]?.focus()
  }, [editing, itemCount])
  const edit = (items: string[], focus: number | null) => {
    focusAt.current = focus
    setDraft({ items, version: draft?.version ?? group.version })
  }
  const change = useAnnouncementChange(id)
  const current = group.announcement?.deleted ? null : group.announcement
  const canManage = !!group.owner && group.can_manage
  const next = draft ? announcementText(draft.items) : ''
  const tooLong = Array.from(next).length > MAX_ANNOUNCEMENT_RUNES
  const conflict = change.error instanceof ApiError && change.error.status === 409
  const changed = draft !== null && group.version !== draft.version
  const remove = async () => {
    const version = group.version
    if (await confirmAction({ title: '删除群公告', message: '删除后不再置顶，历史版本仍可查看。', confirmLabel: '确认删除', danger: true })) {
      change.mutate({ content: null, version })
    }
  }

  return (
    <div className="space-y-4">
      {current ? <Version entry={current} /> : <p className="text-sm text-text-secondary">暂无群公告</p>}
      {draft && (
        <div role="group" aria-labelledby={`${field}-label`} className="space-y-2">
          <div id={`${field}-label`} className="text-sm font-medium">公告分条</div>
          <ol className="space-y-2">
            {draft.items.map((item, i) => (
              <li key={i} className="flex items-center gap-2">
                <span aria-hidden className="w-5 flex-none text-right text-xs text-text-tertiary tabular-nums">{i + 1}.</span>
                <input
                  ref={(el) => { itemRefs.current[i] = el }}
                  type="text"
                  aria-label={`第 ${i + 1} 条`}
                  className={INPUT_CLASS}
                  value={item}
                  disabled={change.isPending}
                  onChange={(e) => setDraft({ ...draft, items: draft.items.map((v, j) => (j === i ? e.target.value : v)) })}
                />
                <button
                  type="button"
                  aria-label={`删去第 ${i + 1} 条`}
                  disabled={change.isPending || draft.items.length === 1}
                  // 焦点落到补上来的那一条上（删的是最后一条时落到新的最后一条）
                  onClick={() => edit(draft.items.filter((_, j) => j !== i), Math.min(i, draft.items.length - 2))}
                  className={removeItem}
                >
                  <X aria-hidden className="h-4 w-4" />
                </button>
              </li>
            ))}
          </ol>
          <Button
            size="sm"
            variant="secondary"
            disabled={change.isPending}
            onClick={() => edit([...draft.items, ''], draft.items.length)}
          >
            <Plus />添加一条
          </Button>
          {tooLong && <InlineError>公告不能超过 {MAX_ANNOUNCEMENT_RUNES} 字</InlineError>}
        </div>
      )}
      {(conflict || (changed && !change.isPending)) ? (
        <InlineError>{draft ? '公告已更新，草稿已保留。请核对最新版本再保存。' : '公告已更新，未删除。请核对最新版本。'}</InlineError>
      ) : change.error ? (
        <InlineError>{errorText(change.error, '更新群公告失败')}</InlineError>
      ) : null}
      <div className="flex flex-wrap gap-2">
        {draft ? (
          <>
            {canManage && (changed ? (
              <Button size="sm" disabled={change.isPending} onClick={() => {
                change.reset()
                setDraft({ ...draft, version: group.version })
              }}>保留草稿，基于第 {group.version} 版继续</Button>
            ) : (
              <Button
                size="sm"
                disabled={change.isPending || conflict || tooLong || !next || next === current?.content}
                onClick={() => change.mutate({ ...draft, content: next }, { onSuccess: () => setDraft(null) })}
              >{current ? '保存修改' : '发布'}</Button>
            ))}
            <Button size="sm" variant="secondary" disabled={change.isPending} onClick={() => { change.reset(); setDraft(null) }}>取消</Button>
          </>
        ) : canManage && (
          <>
            <Button size="sm" disabled={change.isPending} onClick={() => {
              change.reset()
              edit(current ? announcementItems(current.content) : [''], 0)
            }}><Pencil />{current ? '修改公告' : '发布公告'}</Button>
            {current && <Button size="sm" variant="danger" disabled={change.isPending} onClick={() => void remove()}><Trash2 />删除公告</Button>}
          </>
        )}
        {group.version > 0 && (
          <Button size="sm" variant="ghost" aria-expanded={history} onClick={() => setHistory(!history)}>
            <History />{history ? '收起历史版本' : '历史版本'}
          </Button>
        )}
      </div>
      {history && <HistoryList id={id} />}
    </div>
  )
}
