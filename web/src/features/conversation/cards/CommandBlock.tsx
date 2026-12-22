import { useState, type ReactNode } from 'react'
import { CornerUpLeft, Download, Reply, Undo2, User } from 'lucide-react'
import { attachmentDownloadUrl } from '@/api/attachments'
import { errorText } from '@/api/client'
import { withdrawDiscussion } from '@/api/conversations'
import type { Message, MessageIntent } from '@/api/types'
import { CopyButton } from '@/components/CopyButton'
import { toast } from '@/components/ui/toast'
import { agentLabel } from '@/lib/agentColor'
import { humanBytes, clockTime, fullTime } from '@/lib/format'
import { cn } from '@/lib/utils'
import { useConversationStore } from '@/stores/conversation'
import { WorkItemRefChips } from '@/features/workgroup/WorkItemRefs'
import { authorLabel } from '../citations'
import { classifyMessage } from '../messageKind'
import { TITLE_CLASS } from './CardHeader'

const actionClass = 'inline-flex h-7 w-7 items-center justify-center rounded-md text-text-tertiary transition-colors hover:bg-surface-2 hover:text-accent disabled:opacity-50'

/**
 * 自动识别的消息照实际怎么处理的标：判成提问是「提问」，判不出来（既没有执行也没有回答）是「未处理」，
 * 其余是「指令」。结论记在那条消息上，判出来之前先按指令显示。
 */
function purposeLabel(intent: MessageIntent | undefined) {
  if (intent === 'ask') return '提问'
  if (intent === 'undetermined') return '未处理'
  return '指令'
}

export function ReplyButton({ msg }: { msg: Message }) {
  function reply() {
    window.dispatchEvent(new CustomEvent('workgroup:reply', { detail: { conversationId: msg.conversation_id, seq: msg.seq } }))
  }
  return (
    <button type="button" aria-label="回复" title="回复" onClick={reply} className={actionClass}>
      <Reply aria-hidden className="h-3.5 w-3.5" />
    </button>
  )
}

function WithdrawButton({ msg }: { msg: Message }) {
  const [busy, setBusy] = useState(false)
  async function withdraw() {
    setBusy(true)
    try {
      const event = await withdrawDiscussion(msg.conversation_id, msg.seq)
      // 请求期间可能切到另一群，不要把回执写入其他会话的状态。
      const store = useConversationStore.getState()
      if (store.messages[0]?.conversation_id === msg.conversation_id) store.ingest(event)
    } catch (err) {
      toast.error(errorText(err, '撤回失败'))
    } finally {
      setBusy(false)
    }
  }
  return (
    <button type="button" aria-label="撤回" title="撤回" onClick={withdraw} disabled={busy} className={actionClass}>
      <Undo2 aria-hidden className="h-3.5 w-3.5" />
    </button>
  )
}

type OriginalLinkProps = Pick<CommandBlockProps, 'original' | 'username' | 'names' | 'onJump'> & {
  /** 链接上的说法，缺省是回应轮的「回应 某人」；回执用「来自某人的消息」。 */
  text?: (name: string) => string
}

/** 回到原消息的入口：写着回应（或这一步）针对的是谁的消息，点开定位到它。原消息已不在会话里时不出。 */
export function OriginalLink({ original, username, names, onJump, text = (name) => `回应 ${name}` }: OriginalLinkProps) {
  if (!original) return null
  const name = authorLabel(original, names, username)
  return (
    <button
      type="button"
      className="inline-flex h-7 max-w-64 items-center gap-1 rounded px-1.5 text-xs text-accent hover:bg-accent-soft"
      title="回到原消息"
      aria-label={`回到原消息：${name}`}
      onClick={() => onJump(original.seq)}
    >
      <CornerUpLeft size={14} aria-hidden className="w-3.5 flex-none" />
      <span className="truncate">{text(name)}</span>
    </button>
  )
}

interface CommandBlockProps {
  msg: Message
  username: string
  owner: string | null
  names: ReadonlyMap<string, string>
  topic?: ReactNode
  original?: Message
  onJump: (seq: number) => void
  copied: boolean
  onCopy: () => void
}

// 引用从原消息现取，只取公开正文，撤回后不保留摘录。
function Quote({ original, username, names, onJump }: Pick<CommandBlockProps, 'original' | 'username' | 'names' | 'onJump'>) {
  if (!original) return <p className="mt-1 text-xs text-text-tertiary">原消息不可用</p>
  const tag = classifyMessage(original)
  const name = authorLabel(original, names, username)
  const text = tag === 'discussion' && original.metadata?.withdrawn === true ? '消息已撤回'
    : tag === 'reasoning' ? original.metadata?.text || original.content
    : original.content || original.metadata?.attachments?.[0]?.name
  return (
    <button
      type="button"
      className="mt-1 block w-full truncate rounded-r-md border-l-2 border-accent/50 bg-background/60 px-2 py-1 text-left text-xs text-text-secondary hover:text-accent"
      title="跳到原消息"
      aria-label={`跳到原消息：${name} · ${text?.slice(0, 80) ?? ''}`}
      onClick={() => onJump(original.seq)}
    >
      {name} · {text?.slice(0, 80)}
    </button>
  )
}

export function CommandBlock({ msg, username, owner, names, original, topic, onJump, copied, onCopy }: CommandBlockProps) {
  const { content, created_at: createdAt, metadata } = msg
  const discussion = classifyMessage(msg) === 'discussion'
  const mine = !!username && metadata?.actor === username
  const withdrawn = discussion && metadata?.withdrawn === true
  const attachments = metadata?.attachments
  const right = mine || (!discussion && !metadata?.actor)
  return (
    <div data-card={discussion ? 'discussion' : 'command'} className={cn('flex pb-6', right && 'justify-end')}>
      <div className={cn('flex w-full max-w-3xl flex-col', right && 'items-end')}>
        <div className={cn('flex w-full gap-3', !right && 'flex-row-reverse')}>
          <div className={cn('min-w-0 flex-1 rounded-2xl px-4 py-2', right ? 'rounded-tr-md bg-accent-soft' : 'rounded-tl-md bg-surface')}>
            <div className="flex flex-wrap items-center gap-1.5 text-xs text-text-secondary">
              <span className={`break-all text-accent ${TITLE_CLASS}`}>{authorLabel(msg, names, username)}</span>
              {owner && metadata?.actor === owner && <span className="rounded-md bg-accent/10 px-1.5 py-0.5 text-accent">群主</span>}
              {!discussion && !metadata?.ask_only && !metadata?.mentions?.includes('assistant') && <span>{purposeLabel(metadata?.intent)}</span>}
              {!withdrawn && metadata?.mentions?.map((code) => (
                <span key={code} className="break-all text-accent">@{code === 'all' ? '所有人' : names.get(code) || agentLabel(code)}</span>
              ))}
            </div>
            {withdrawn ? <p className="mt-1 text-sm text-text-secondary">消息已撤回</p> : (
              <>
                {!!metadata?.reply_to && <Quote original={original} username={username} names={names} onJump={onJump} />}
                {content && <div className="mt-1 whitespace-pre-wrap break-words text-sm leading-relaxed text-text">{content}</div>}
                <WorkItemRefChips refs={metadata?.refs} conversationId={msg.conversation_id} />
                {attachments && attachments.length > 0 && (
                  <div className="mt-2 flex flex-wrap gap-1.5">
                    {attachments.map((a) => (
                      <a
                        key={a.path}
                        href={attachmentDownloadUrl(a.path)}
                        download={a.name}
                        title={`下载 ${a.name}（${humanBytes(a.size)}）`}
                        className="inline-flex max-w-[240px] items-center gap-1.5 rounded-lg border border-accent/20 bg-background px-2 py-1 text-xs text-accent transition-colors hover:border-accent hover:bg-accent/10"
                      >
                        <Download className="h-3 w-3 flex-shrink-0" />
                        <span className="truncate">{a.name}</span>
                        <span className="flex-shrink-0 tabular-nums opacity-75">{humanBytes(a.size)}</span>
                      </a>
                    ))}
                  </div>
                )}
              </>
            )}
          </div>
          <span aria-hidden className="flex h-7 w-7 flex-none items-center justify-center rounded-full bg-accent/10">
            <User className="h-4 w-4 text-accent" />
          </span>
        </div>
        <div className="mx-8 mt-1.5 flex flex-wrap items-center gap-2">
          {createdAt && (
            <time className="px-1 text-xs text-text-tertiary tabular-nums" dateTime={createdAt} title={fullTime(createdAt)}>
              {clockTime(createdAt)}
            </time>
          )}
          {topic}
          {!withdrawn && (
            <>
              <CopyButton copied={copied} onClick={onCopy} size="sm" />
              <ReplyButton msg={msg} />
              {discussion && mine && <WithdrawButton msg={msg} />}
            </>
          )}
        </div>
      </div>
    </div>
  )
}
