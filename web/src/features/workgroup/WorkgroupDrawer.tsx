import { useId, useMemo, useRef } from 'react'
import { laneAuthor, useConversationStore } from '@/stores/conversation'
import * as Dialog from '@radix-ui/react-dialog'
import { AtSign, ChevronRight, ListFilter, Megaphone, UserRound, Users } from 'lucide-react'
import { errorText } from '@/api/client'
import type { Workgroup } from '@/api/workgroup'
import { Button } from '@/components/ui/Button'
import { DialogClose } from '@/components/ui/DialogClose'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { useReturnFocus } from '@/hooks/useReturnFocus'
import { MemberAvatar } from './MemberAvatar'
import { AnnouncementPanel } from './AnnouncementPanel'
import { announcementItems } from './announcement'
import { agentsAtWork, MEMBER_STATUS_LABEL, memberStatus, type MemberActivity, type TaskSituation } from './memberStatus'
import { useAwaitingApprovers } from './useWorkgroupQueries'
import { ASSISTANT_MEMBER, type WorkgroupPanel } from './useWorkgroup'

interface GroupProps {
  hasTask: boolean
  group?: Workgroup
  onOpen: (panel: WorkgroupPanel) => void
}

export function WorkgroupButtons({ hasTask, group, onOpen }: GroupProps) {
  return (
    <div className="flex items-center gap-1">
      <Button variant="ghost" size="xs" onClick={() => onOpen('members')}>
        <Users />{hasTask ? '群成员' : '会话成员'}
        {!hasTask ? ' 2' : group && ` ${group.members.length + (group.owner ? 2 : 1)}`}
      </Button>
      {hasTask && <Button variant="ghost" size="xs" onClick={() => onOpen('announcement')}><Megaphone />群公告</Button>}
    </div>
  )
}

// 固定在消息区上方的一行：有公告才占位，露第一条，分了几条跟着说明——其余的在抽屉里读。它在滚动区
// 之外，读历史时不会滚走，更新也不动阅读位置。
export function AnnouncementBar({ group, onOpen }: Omit<GroupProps, 'hasTask'>) {
  const summaryId = useId()
  const entry = group?.announcement
  if (!entry || entry.deleted) return null
  const items = announcementItems(entry.content)
  return (
    <button
      type="button"
      className="flex w-full shrink-0 items-center gap-2 border-b border-border bg-surface px-4 py-2 text-left text-sm hover:bg-surface-2"
      aria-label="展开群公告"
      aria-describedby={summaryId}
      onClick={() => onOpen('announcement')}
    >
      <Megaphone aria-hidden className="h-4 w-4 shrink-0 text-text-secondary" />
      <span id={summaryId} className="flex min-w-0 flex-1 items-center gap-2">
        <span className="truncate">{items[0]}</span>
        {items.length > 1 && <span className="shrink-0 text-xs text-text-secondary">等 {items.length} 条</span>}
      </span>
      <ChevronRight aria-hidden className="h-4 w-4 shrink-0 text-text-secondary" />
    </button>
  )
}

interface DrawerProps {
  id: string
  panel: WorkgroupPanel
  hasTask: boolean
  group?: Workgroup
  error: unknown
  onRetry: () => void
  onClose: () => void
  agents: string[]
  onAgentsChange: (names: string[]) => void
  /** 所属任务此刻的处境（见 memberStatus 的 TaskSituation） */
  task: TaskSituation
  taskId?: string
}

const NOBODY: ReadonlySet<string> = new Set()

export function WorkgroupDrawer({ id, panel, hasTask, group, error, onRetry, onClose, agents, onAgentsChange, task, taskId }: DrawerProps) {
  const returnFocus = useReturnFocus(true)
  const messages = useConversationStore((state) => state.messages)
  const live = useConversationStore((state) => state.liveOrder)
  const awaitingReply = useConversationStore((state) => state.awaitingReply)
  const working = useMemo(() => agentsAtWork(messages, live), [messages, live])
  const awaiting = useAwaitingApprovers(taskId ?? null, hasTask && task === 'running').data ?? NOBODY
  // 每个状态都有可核实的依据（见 memberStatus）；助手不受任务暂停、结束影响，只在回答时算在工作。
  const activity: MemberActivity = {
    task,
    working,
    awaiting,
    answering: awaitingReply || live.some((key) => laneAuthor(key) === 'assistant'),
  }
  const statusOf = (code: string) => {
    const status = memberStatus(code, activity)
    return code === 'assistant' && status === 'working' ? '回答中' : MEMBER_STATUS_LABEL[status]
  }
  // 抽屉开在时间线之外，名册取自属性而不是上下文
  const members = [ASSISTANT_MEMBER, ...(group?.members ?? [])]
  // 等 Radix 释放焦点后再通知输入框，否则会被抽屉夺回焦点。
  const mention = useRef<string | null>(null)
  const announcement = hasTask && panel === 'announcement'
  return (
    <Dialog.Root open onOpenChange={(open) => { if (!open) onClose() }}>
      <Dialog.Portal>
        <Dialog.Overlay className="app-overlay" />
        <Dialog.Content
          className="tac-modal fixed inset-y-0 right-0 flex w-full max-w-md flex-col border-l border-border bg-surface text-text shadow-xl"
          aria-describedby={undefined}
          onCloseAutoFocus={(event) => {
            const code = mention.current
            if (!code) return returnFocus(event)
            event.preventDefault()
            window.dispatchEvent(new CustomEvent('workgroup:mention', { detail: { code, conversationId: id } }))
          }}
        >
          <header className="flex items-center justify-between border-b border-border px-5 py-3">
            <Dialog.Title className="text-base font-semibold">{announcement ? '群公告' : hasTask ? '群成员' : '会话成员'}</Dialog.Title>
            <DialogClose />
          </header>
          <div tabIndex={0} className="min-h-0 flex-1 overflow-y-auto p-5">
            {hasTask && group && !!error && (
              <ErrorState className="mb-4 py-2" title="工作群刷新失败" message={errorText(error, '请稍后重试')} onRetry={onRetry} />
            )}
            {hasTask && !group ? (
              error ? <ErrorState title="工作群加载失败" message={errorText(error, '请稍后重试')} onRetry={onRetry} /> : <LoadingState />
            ) : announcement && group ? (
              <AnnouncementPanel id={id} group={group} />
            ) : (
              <ul className="divide-y divide-border text-sm">
                <li className="flex items-center gap-3 pb-4">
                  <UserRound aria-hidden className="mx-2 h-4 w-4 shrink-0" />
                  {hasTask ? (
                    <div className="min-w-0 [overflow-wrap:anywhere]">
                      {group?.owner ? (
                        <>
                          {/* 自己就是群主时先说「你」，账号名跟在后面——与顶栏名册条同一个说法 */}
                          <strong>{group.can_manage ? `你（${group.owner}）` : group.owner}</strong>
                          <span className="ml-2 text-xs text-text-secondary">群主</span>
                        </>
                      ) : '群主待确认'}
                      {/* 群主的职责是固定的产品定义，与服务端给助手看的名册是同一句，这里不另存一份 */}
                      <p className="mt-1 whitespace-pre-wrap text-xs leading-relaxed text-text-secondary">{group?.owner_duty}</p>
                    </div>
                  ) : '你'}
                </li>
                {members.map(({ code, name, description }) => {
                  const selected = agents.length === 1 && agents[0] === code
                  return (
                    <li key={code} className="flex items-start gap-3 py-4">
                      <MemberAvatar code={code} />
                      <div className="min-w-0 space-y-2 [overflow-wrap:anywhere]">
                        <div className="flex flex-wrap items-center gap-2">
                          <strong>{name}</strong>
                          <span className="text-xs text-text-tertiary">{statusOf(code)}</span>
                        </div>
                        <p className="whitespace-pre-wrap text-xs leading-relaxed text-text-secondary">{description}</p>
                        <div className="flex flex-wrap gap-1.5">
                          <Button variant="secondary" size="xs" aria-label={`提及${name}`} onClick={() => {
                            mention.current = code
                            onClose()
                          }}><AtSign />提及</Button>
                          <Button
                            variant="ghost" size="xs" aria-pressed={selected}
                            aria-label={selected ? '查看全部发言' : `只看${name}发言`}
                            onClick={() => onAgentsChange(selected ? [] : [code])}
                          >
                            <ListFilter />{selected ? '查看全部发言' : '只看发言'}
                          </Button>
                        </div>
                      </div>
                    </li>
                  )
                })}
              </ul>
            )}
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  )
}
