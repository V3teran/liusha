import { useRef } from 'react'
import * as Dialog from '@radix-ui/react-dialog'
import { MessageSquareText, Reply } from 'lucide-react'
import type { Message } from '@/api/types'
import { DialogClose } from '@/components/ui/DialogClose'
import { useReturnFocus } from '@/hooks/useReturnFocus'
import { fullTime } from '@/lib/format'
import { authorLabel } from '../conversation/citations'
import { classifyMessage } from '../conversation/messageKind'
import { WorkItemRefChips } from './WorkItemRefs'

// 消息流已按序号排序，回复只指向更早的消息。只索引序号，不保存第二份可撤回正文。
// 可以被回复的：人说的话、助手与各智能体的结论、成员在群里的发言与求答、坐实的发现（正式结果也要
// 能就地讨论）、讨论本身。挂进话题的是一切带着回复发出的话：公开讨论的回复、被点名之后工作成员的
// 回应轮、助手的回答、群主在问助手与任务方式下对一条消息的追问与跟进。同一条结果周围说过的话不按
// 输入框当时选的用途分开算——换了用途就不算它的讨论，群主没法预料。
export function topicIndex(messages: readonly Message[]) {
  const roots = new Map<number, number>()
  const threads = new Map<number, number[]>()
  const id = messages[0]?.conversation_id
  for (const m of messages) {
    if (m.conversation_id !== id) continue
    const kind = classifyMessage(m)
    if (!['user', 'assistant', 'reasoning', 'discussion', 'speech', 'finding'].includes(kind)) continue
    const parent = ['user', 'discussion', 'assistant', 'reasoning'].includes(kind) ? m.metadata?.reply_to : undefined
    const root = parent && parent < m.seq ? roots.get(parent) : undefined
    roots.set(m.seq, root ?? m.seq)
    if (!root) continue
    const seqs = threads.get(root) ?? [root]
    seqs.push(m.seq)
    threads.set(root, seqs)
  }
  return { roots, threads }
}

export function TopicButton({ count, onOpen }: { count: number; onOpen: () => void }) {
  return (
    <button type="button" onClick={onOpen} className="inline-flex h-7 items-center gap-1 rounded px-1.5 text-xs text-accent hover:bg-accent-soft">
      <MessageSquareText size={14} aria-hidden />查看话题 · {count} 条回复
    </button>
  )
}

/** 话题里一条消息的正文：一轮的结论取协议叙述，坐实的发现取它的标题。 */
function topicBody(msg: Message): string {
  const kind = classifyMessage(msg)
  if (kind === 'reasoning') return msg.metadata?.text || msg.content
  if (kind === 'finding') return msg.metadata?.summary || ''
  return msg.content
}

interface Props {
  seqs: number[]
  messages: ReadonlyMap<number, Message>
  names: ReadonlyMap<string, string>
  username: string
  onClose: () => void
  onJump: (seq: number) => void
}

export function DiscussionTopic({ seqs, messages, names, username, onClose, onJump }: Props) {
  const returnFocus = useReturnFocus(true)
  const next = useRef<(() => void) | null>(null)
  function leave(action: () => void) {
    next.current = action
    onClose()
  }
  return (
    <Dialog.Root open onOpenChange={(open) => { if (!open) onClose() }}>
      <Dialog.Portal>
        <Dialog.Overlay className="app-overlay" />
        <Dialog.Content className="tac-modal fixed inset-y-0 right-0 flex w-full max-w-lg flex-col border-l border-border bg-surface text-text shadow-xl"
          aria-describedby={undefined} onCloseAutoFocus={(event) => {
            if (!next.current) return returnFocus(event)
            event.preventDefault()
            next.current()
          }}>
          <header className="flex items-center justify-between border-b border-border px-5 py-3">
            <Dialog.Title className="font-semibold">话题 · {seqs.length - 1} 条回复</Dialog.Title>
            <DialogClose />
          </header>
          <ol aria-label="话题消息" className="min-h-0 divide-y divide-border overflow-y-auto px-5 text-sm">
            {seqs.map((seq, index) => {
              const msg = messages.get(seq)!
              const author = authorLabel(msg, names, username)
              const withdrawn = msg.metadata?.withdrawn === true
              const parent = msg.metadata?.reply_to
              const body = topicBody(msg)
              return (
                <li key={seq} id={`topic-${seq}`} className="space-y-2 py-4 [overflow-wrap:anywhere]">
                  <div className="flex flex-wrap items-baseline gap-2">
                    <strong>{author}</strong>
                    {index === 0 && <span className="text-xs text-accent">原消息</span>}
                    {msg.created_at && <time className="text-xs text-text-tertiary" dateTime={msg.created_at}>{fullTime(msg.created_at)}</time>}
                  </div>
                  {parent && index > 0 && parent !== seqs[0] && (
                    <button type="button" className="text-xs text-text-secondary hover:text-accent"
                      onClick={() => document.getElementById(`topic-${parent}`)?.scrollIntoView({ block: 'center' })}>查看上级回复</button>
                  )}
                  <p className="whitespace-pre-wrap">{withdrawn ? '消息已撤回' : body || msg.metadata?.attachments?.[0]?.name || '工作记录'}</p>
                  {!withdrawn && <WorkItemRefChips refs={msg.metadata?.refs} conversationId={msg.conversation_id} />}
                  <div className="flex gap-4 text-xs text-accent">
                    <button type="button" onClick={() => leave(() => onJump(seq))}>在消息流中定位</button>
                    {!withdrawn && <button type="button" className="inline-flex items-center gap-1" onClick={() => leave(() => {
                      window.dispatchEvent(new CustomEvent('workgroup:reply', { detail: { conversationId: msg.conversation_id, seq } }))
                    })}><Reply size={14} aria-hidden />回复这条</button>}
                  </div>
                </li>
              )
            })}
          </ol>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  )
}
