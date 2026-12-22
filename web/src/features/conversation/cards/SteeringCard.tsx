import type { ReactNode } from 'react'
import { Ban, Check, Eye, Fence, ListPlus, MessageSquarePlus, PencilLine, X, type LucideIcon } from 'lucide-react'
import type { Message } from '@/api/types'

interface SteeringCardProps {
  msg: Message
  /** 底部的入口：这一步来自群里的某条消息时，回到那条消息。原消息与怎么定位由时间线知道，它给进来。 */
  source?: ReactNode
}

interface SteeringShape {
  icon: LucideIcon
  label: string
  /** 正文前的引导词（否决的正文是原因）。 */
  lead?: string
}

function steeringShape(op: string, vetoAction = false): SteeringShape {
  switch (op) {
    case 'goal_adjusted':
      return { icon: PencilLine, label: '目标已调整' }
    case 'goal_appended':
      return { icon: MessageSquarePlus, label: '已追加到任务目标' }
    case 'action_assigned':
      return { icon: ListPlus, label: '已指派动作' }
    case 'action_rejected':
      return { icon: Ban, label: '已否决动作', lead: '原因：' }
    case 'review_requested':
      return { icon: Eye, label: '已请监察者复核' }
    case 'approval_approved':
      return { icon: Check, label: '已批准审批' }
    case 'approval_rejected':
      // 连动作一起否决的：这一个动作的其余步骤也不做，智能体只交回已经查明的事实
      return { icon: X, label: vetoAction ? '已驳回审批并否决动作' : '已驳回审批', lead: '理由：' }
    case 'constraints_updated':
      return { icon: Fence, label: '批次约束已更新' }
    default:
      return { icon: PencilLine, label: op }
  }
}

// SteeringCard 是运行中引导的回执（kind=steering）：人修正方向的记录，正文是实际写入的
// 内容（新目标全文 / 追加的要求 / 指派的指令 / 否决原因）。与任务状态节点同为居中系统
// 窄条形态，正文保留换行——目标被覆盖改写后，时间线是变更唯一的历史。
// 来自群消息的那几步（追加要求、指派动作、请复核）带着回到原消息的入口：回执说的是哪句话办成的，点得回去。
export function SteeringCard({ msg, source }: SteeringCardProps) {
  const md = msg.metadata
  const shape = steeringShape(md?.op ?? '', md?.veto_action === true)
  const Icon = shape.icon
  const notes: string[] = []
  if (typeof md?.withdrawn === 'number' && md.withdrawn > 0) notes.push(`撤回 ${md.withdrawn} 个未开始的规划动作`)
  return (
    <div className="flex justify-center py-1.5" data-card="steering">
      <div className="flex max-w-[85%] flex-col items-center gap-1 rounded-xl border border-border bg-surface-2 px-4 py-1.5 text-xs" role="status">
        <span className="inline-flex flex-wrap items-center justify-center gap-x-2 gap-y-0.5">
          <span className="inline-flex items-center gap-1.5 font-medium text-accent">
            <Icon className="h-3.5 w-3.5" aria-hidden />
            {shape.label}
          </span>
          {notes.length > 0 && <span className="text-text-secondary">{notes.join(' · ')}</span>}
        </span>
        {msg.content && (
          <p className="whitespace-pre-wrap break-words text-left leading-relaxed text-text-secondary">
            {shape.lead}
            {msg.content}
          </p>
        )}
        {source}
      </div>
    </div>
  )
}
