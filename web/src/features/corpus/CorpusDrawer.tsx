import { useEffect, useId, useState } from 'react'
import * as Dialog from '@radix-ui/react-dialog'
import { Pencil, Trash2 } from 'lucide-react'
import { errorText } from '@/api/client'
import type { CorpusCitation, CorpusDraft, CorpusEntry } from '@/api/corpus'
import { Button } from '@/components/ui/Button'
import { FIELD_LABEL_CLASS, SECTION_TITLE_CLASS } from '@/components/ui/control'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { confirmDiscard } from '@/components/ui/confirm'
import { JumpLinks } from '@/features/relations/TaskJumpLinks'
import { taskJumps } from '@/features/relations/taskJumps'
import { adoptionOutcomeColor, adoptionOutcomeLabel, corpusScopeLabel, corpusSourceColor, corpusSourceLabel } from './corpus'
import { useDirtyDraft } from '@/hooks/useDirtyDraft'
import { fullTime } from '@/lib/format'
import { cn } from '@/lib/utils'
import { CorpusScopeSelect } from './CorpusScopeSelect'
import { CorpusTextFields, draftValid } from './CorpusTextFields'
import { useCorpusDetail, useDeleteCorpusEntry, useUpdateCorpusEntry } from './useCorpusQueries'
import { DialogClose } from '@/components/ui/DialogClose'
import { ErrorState } from '@/components/ui/ErrorState'
import { InlineError } from '@/components/ui/InlineError'
import { LoadingState } from '@/components/ui/LoadingState'
import { useReturnFocus } from '@/hooks/useReturnFocus'

interface CorpusDrawerProps {
  /** 打开的条目 ID；空 = 关闭 */
  id: string
  /** 列表里已有的行，详情取回前先撑住 */
  placeholder: CorpusEntry | null
  /** 语义检索启用时才标注「待建索引」（字面检索不需要向量） */
  semantic: boolean
  onClose: () => void
}

/** 编辑态的草稿与原值比较出的改动（只提交改了的字段）。 */
function changesOf(entry: CorpusEntry, d: CorpusDraft): Partial<CorpusDraft> {
  const out: Partial<CorpusDraft> = {}
  if (d.title.trim() !== entry.title) out.title = d.title
  if (d.content.trim() !== entry.content) out.content = d.content
  if (d.scenario !== (entry.scenario?.code ?? null)) out.scenario = d.scenario
  return out
}

function draftOf(e: CorpusEntry): CorpusDraft {
  return {
    title: e.title,
    content: e.content,
    scenario: e.scenario?.code ?? null,
  }
}

function CitationHistory({ citations }: { citations: CorpusCitation[] }) {
  if (!citations.length) return <p className="text-text-tertiary">原始引用未记录</p>
  const entries = citations.map(({ code, snapshot, adopted_at }, index) => (
    <div key={code ?? `unknown-${index}`} className="space-y-1 wrap-anywhere">
      {snapshot ? (
        <>
          <p className="font-medium text-text">{code} · {snapshot.title}</p>
          <p className="text-2xs text-text-tertiary">
            {corpusSourceLabel(snapshot.source)} · 版本时间 <time dateTime={snapshot.updated_at} title={snapshot.updated_at}>{fullTime(snapshot.updated_at)}</time>
          </p>
          <p className="whitespace-pre-wrap leading-relaxed">{snapshot.content}</p>
        </>
      ) : <p className="text-text-tertiary">{code ? `${code} · 引用版本不明` : '原编号与引用版本不明'}</p>}
      {citations.length > 1 && <p className="text-2xs text-text-tertiary">引用于 {fullTime(adopted_at)}</p>}
    </div>
  ))
  if (!citations.some((c) => c.snapshot)) return <div className="space-y-2">{entries}</div>
  return (
    <details>
      <summary className="cursor-pointer text-accent">查看原始引用（{citations.length}）</summary>
      <div className="mt-2 space-y-3 rounded-md bg-surface-2 p-3">{entries}</div>
    </details>
  )
}

export function CorpusDrawer({ id, placeholder, semantic, onClose }: CorpusDrawerProps) {
  const detail = useCorpusDetail(id)
  const entry = detail.data?.entry ?? placeholder
  const confirmations = detail.data?.confirmations ?? []
  const adoptions = detail.data?.adoptions ?? []
  const update = useUpdateCorpusEntry()
  const remove = useDeleteCorpusEntry()
  const edit = useDirtyDraft<CorpusDraft>()
  const draft = edit.draft
  const editing = draft !== null
  const [confirmDelete, setConfirmDelete] = useState(false)
  const scopeId = useId()

  // 换了条目就退出编辑（草稿属于上一条）
  useEffect(() => {
    edit.close()
    update.reset()
    // eslint-disable-next-line react-hooks/exhaustive-deps -- 只随条目切换
  }, [id])

  const startEdit = () => {
    if (!entry) return
    update.reset()
    edit.open(draftOf(entry))
  }

  const changes = entry && draft ? changesOf(entry, draft) : {}
  const textChanged = changes.title !== undefined || changes.content !== undefined
  const canSave = draft !== null && Object.keys(changes).length > 0 && draftValid(draft)

  const save = () => {
    if (!entry || !canSave) return
    update.mutate({ id: entry.id, changes }, { onSuccess: () => edit.close() })
  }

  // 有未保存的修改时要离开编辑（关闭抽屉或取消）：先确认丢弃，确认后才离开
  const guard = (action: () => void) => async () => {
    if (edit.isDirty && !(await confirmDiscard())) return
    action()
  }
  const cancelEdit = guard(() => edit.close())
  const close = guard(onClose)

  const returnFocus = useReturnFocus(id !== '')
  return (
    <Dialog.Root open={id !== ''} onOpenChange={(open) => !open && void close()}>
      <Dialog.Portal>
        <Dialog.Overlay className="app-overlay" />
        <Dialog.Content
          className={cn(
            // 窄屏占满宽度（定宽会把左半截推出屏幕），sm 起是右侧定宽抽屉：贴边不圆角，一道左描边与页面分界
            'tac-modal fixed inset-y-0 right-0 flex h-full w-full flex-col bg-surface shadow-2xl sm:max-w-[640px] sm:border-l sm:border-border',
          )}
          onCloseAutoFocus={returnFocus}
        >
          <div className="flex items-start justify-between gap-4 border-b border-border px-5 py-4">
            <div className="min-w-0 flex-1">
              {entry && (
                // 来源与列表同一写法（同色文字）；适用范围、索引状态是说明文字
                <div className="mb-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
                  <span className="text-text-tertiary">{entry.code}</span>
                  <span style={{ color: corpusSourceColor(entry.source) }}>{corpusSourceLabel(entry.source)}</span>
                  <span className="text-text-secondary">{corpusScopeLabel(entry.scenario)}</span>
                  {semantic && !entry.indexed && <span className="text-text-tertiary">待建索引</span>}
                </div>
              )}
              <Dialog.Title className="break-words text-base font-semibold leading-snug text-text">{entry?.title ?? '知识'}</Dialog.Title>
              <Dialog.Description className="sr-only">知识条目详情</Dialog.Description>
            </div>
            <DialogClose />
          </div>

          <div className="flex-1 overflow-y-auto px-5 py-4">
            {detail.isError && !draft ? (
              <ErrorState message={errorText(detail.error, '加载失败')} onRetry={() => void detail.refetch()} />
            ) : !entry || !detail.data ? (
              <LoadingState />
            ) : draft ? (
              <div className="flex flex-col gap-4">
                <div className="flex flex-col gap-1.5">
                  <label htmlFor={scopeId} className={FIELD_LABEL_CLASS}>
                    适用范围
                  </label>
                  <CorpusScopeSelect
                    id={scopeId}
                    value={draft.scenario}
                    onChange={(scenario) => edit.patch({ scenario })}
                  />
                </div>
                <CorpusTextFields value={draft} onChange={edit.setDraft} contentRows={14} />
              </div>
            ) : (
              <div className="flex flex-col gap-6">
                <p className="whitespace-pre-wrap break-words text-sm leading-relaxed text-text">{entry.content}</p>

                <section aria-labelledby={`${scopeId}-confirmations`}>
                  <h3 id={`${scopeId}-confirmations`} className={cn(SECTION_TITLE_CLASS, 'mb-2')}>
                    印证{' '}
                    <span className="font-normal tabular-nums text-text-tertiary">{confirmations.length}</span>
                  </h3>
                  {confirmations.length === 0 ? (
                    <p className="text-xs text-text-tertiary">
                      {entry.source === 'expert' ? '尚无任务印证这条人工编写的知识。' : '沉淀它的任务已被删除。'}
                    </p>
                  ) : (
                    <ul className="flex flex-col divide-y divide-border-subtle rounded-lg border border-border">
                      {confirmations.map((c) => (
                        <li key={c.task_id} className="flex items-center gap-3 px-3 py-2">
                          <div className="min-w-0 flex-1">
                            <p className="truncate text-sm text-text" title={c.task_goal}>
                              {c.task_goal.replace(/\s+/g, ' ')}
                            </p>
                            <p className="text-2xs tabular-nums text-text-tertiary">{fullTime(c.confirmed_at)}</p>
                          </div>
                          <JumpLinks
                            size="sm"
                            onNavigate={onClose}
                            jumps={taskJumps(
                              {
                                taskId: c.task_id,
                                conversationId: '',
                                source: '',
                                from: 'task',
                              },
                              ['task'],
                            )}
                          />
                        </li>
                      ))}
                    </ul>
                  )}
                </section>

                <section aria-labelledby={`${scopeId}-adoptions`}>
                  <h3 id={`${scopeId}-adoptions`} className={cn(SECTION_TITLE_CLASS, 'mb-2')}>
                    引用动作{' '}
                    <span className="font-normal tabular-nums text-text-tertiary">{adoptions.length}</span>
                  </h3>
                  {adoptions.length === 0 ? (
                    <p className="text-xs text-text-tertiary">暂无引用动作。</p>
                  ) : (
                    <ul className="flex flex-col divide-y divide-border-subtle rounded-lg border border-border">
                      {adoptions.map((a) => (
                        <li key={a.action_id} className="space-y-2 px-3 py-2 text-xs text-text-secondary">
                          <div className="flex items-center gap-2">
                            <p className="min-w-0 flex-1 wrap-anywhere text-sm text-text">{a.instruction}</p>
                            <span className={cn('shrink-0', adoptionOutcomeColor(a.outcome))}>{adoptionOutcomeLabel(a)}</span>
                            <JumpLinks
                              size="sm"
                              onNavigate={onClose}
                              jumps={taskJumps({ taskId: a.task_id, conversationId: '', source: '', from: 'task' }, ['task'])}
                            />
                          </div>
                          <p className="truncate text-text-tertiary" title={a.task_goal}>{a.task_goal.replace(/\s+/g, ' ')}</p>
                          <p className="text-2xs tabular-nums text-text-tertiary">
                            {a.citations.length <= 1 && `引用于 ${fullTime(a.citations[0]?.adopted_at ?? a.adopted_at)}`}
                            {a.settled_at && `${a.citations.length <= 1 ? ' · ' : ''}落定于 ${fullTime(a.settled_at)}`}
                          </p>
                          <CitationHistory citations={a.citations} />
                        </li>
                      ))}
                    </ul>
                  )}
                  {adoptions.length > 0 && (
                    <p className="mt-2 text-xs text-text-tertiary">
                      按动作去重。动作完成并留下事实或假设算有产出，不代表引用的知识已被证实。
                    </p>
                  )}
                </section>

                <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1.5 text-xs">
                  <dt className={FIELD_LABEL_CLASS}>创建</dt>
                  <dd className="tabular-nums text-text-secondary">{fullTime(entry.created_at)}</dd>
                  <dt className={FIELD_LABEL_CLASS}>更新</dt>
                  <dd className="tabular-nums text-text-secondary">{fullTime(entry.updated_at)}</dd>
                </dl>
              </div>
            )}
          </div>

          {entry && detail.data && (!detail.isError || editing) && (
            <div className="flex flex-wrap items-center gap-2 border-t border-border bg-surface-2 px-5 py-3">
              {editing ? (
                <>
                  {update.isError ? (
                    <InlineError className="mr-auto">{errorText(update.error, '保存失败')}</InlineError>
                  ) : entry.source === 'agent' && textChanged ? (
                    <p className="mr-auto text-xs text-text-secondary">保存后成为人工编写，任务收尾不再改写它</p>
                  ) : (
                    <span className="mr-auto" />
                  )}
                  <Button variant="secondary" disabled={update.isPending} onClick={cancelEdit}>
                    取消
                  </Button>
                  <Button disabled={!canSave || update.isPending} onClick={save}>
                    {update.isPending ? '保存中…' : '保存'}
                  </Button>
                </>
              ) : (
                <>
                  {remove.isError && (
                    <InlineError>{errorText(remove.error, '删除失败')}</InlineError>
                  )}
                  <Button variant="danger" className="mr-auto" onClick={() => setConfirmDelete(true)}>
                    <Trash2 className="h-4 w-4" />
                    删除
                  </Button>
                  <Button variant="secondary" onClick={startEdit}>
                    <Pencil className="h-4 w-4" />
                    编辑
                  </Button>
                </>
              )}
            </div>
          )}

          <ConfirmDialog
            open={confirmDelete}
            onOpenChange={setConfirmDelete}
            danger
            title="删除知识"
            message={`「${entry?.title ?? ''}」删除后不可恢复，印证、引用记录和保留的引用原文一并删除。`}
            confirmLabel="确认删除"
            onConfirm={() => entry && remove.mutate(entry.id, { onSuccess: onClose })}
          />
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  )
}
