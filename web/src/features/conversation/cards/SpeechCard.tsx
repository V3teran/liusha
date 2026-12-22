import type { ReactNode } from 'react'
import type { Message } from '@/api/types'
import { agentLabel } from '@/lib/agentColor'
import { cn } from '@/lib/utils'
import { CardHeader } from './CardHeader'
import { Markdown } from './Markdown'

// 一条求答的处境：等待回应时还开着，之后按怎么结束的写（等待中在任务运行时会轻轻闪，提醒群主）。
const ASK_STATE: Record<'waiting' | 'answered' | 'unanswered' | 'abandoned', { label: string; title: string; className: string }> = {
  waiting: { label: '等待回应', title: '等群主或被点到的成员回应', className: 'bg-accent-soft font-medium text-accent' },
  answered: { label: '已回应', title: '有人回应了这条求答', className: 'bg-surface-2 text-text-tertiary' },
  unanswered: { label: '无人回应', title: '等到时限没有人回应，求答的一方按它自己的判断继续了', className: 'bg-surface-2 text-text-tertiary' },
  abandoned: { label: '已中断', title: '求答的一方没等到回应就中断了', className: 'bg-surface-2 text-text-tertiary' },
}

function askState(ask: NonNullable<Message['metadata']>['ask']): keyof typeof ASK_STATE | undefined {
  if (!ask) return undefined
  if (ask.state === 'waiting') return 'waiting'
  return ask.outcome === 'unanswered' || ask.outcome === 'abandoned' ? ask.outcome : 'answered'
}

/**
 * 成员在工作群里的一条发言或求答：谁在说、说给谁（点名）、说了什么。它是公开发布的消息，不改变
 * 任务——没有逐步的过程卡，正文就是全部。求答多一枚处境标签。
 */
export function SpeechCard({ msg, names, live, actions }: {
  msg: Message
  names: ReadonlyMap<string, string>
  /** 任务在跑：等待中的求答才闪（结束后不会再有回应进来） */
  live: boolean
  /** 身份行后面的操作（看话题、回复） */
  actions?: ReactNode
}) {
  const md = msg.metadata
  const author = md?.agent_name ?? ''
  const state = askState(md?.ask)
  return (
    <div data-card="speech" className="flex flex-col gap-1.5">
      <CardHeader
        agentName={author}
        displayName={names.get(author)}
        activity={state ? '求答' : '发言'}
        extras={
          <>
            {state && (
              <span className={cn('rounded-md px-1.5 py-0.5 text-xs', ASK_STATE[state].className,
                state === 'waiting' && live && 'motion-safe:animate-pulse')}
                title={ASK_STATE[state].title} data-ask-state={state}>
                {ASK_STATE[state].label}
              </span>
            )}
            {md?.mentions?.map((code) => (
              <span key={code} className="break-all text-xs text-accent">@{code === 'all' ? '所有人' : names.get(code) || agentLabel(code)}</span>
            ))}
            {actions}
          </>
        }
      />
      <Markdown content={msg.content} className="text-text" />
    </div>
  )
}
