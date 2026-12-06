import type { HTMLAttributes } from 'react'
import { Hand, UserRoundCheck, UserRoundX } from 'lucide-react'
import { cn } from '@/lib/utils'

/** 角标的共同形制：骑在卡片右上角上（定位见 exploration.css 的 .exp-card-mark），线索的脚印同此 */
const MARK_CLASS = 'exp-card-mark inline-flex h-6 w-6 flex-shrink-0 items-center justify-center'

/**
 * 审批标记：这个节点上有一件事要人拍板，或人已经拍过板。与线索的脚印是同一套位置语法——
 * 线索只落在事实观察上，审批只落在动作与假设上，两个标记不会同时出现在一张卡片上。
 *
 * 字形都与「人」有关；只分「还在等人」与「人已决定」两档——
 *  - 等人批准（ApprovalMarkPending）：琥珀底的圆牌上一只手掌——停，先等人。这是图上唯一一件
 *    请看图的人处理的事，所以它不随卡片退去：点选了别的节点，无关节点的卡片与别的角标一起
 *    退到背景，它还留在原处（exploration.css 的 .exp-card-mark-awaiting）。卡片四边另有一条
 *    警示色粗虚线（.exp-card-awaiting），与标记一起说「在等人」；
 *  - 人已批准（ApprovalMarkApproved）与人已驳回（ApprovalMarkRejected）：中性灰的人形带勾、
 *    带叉。决定之后不再是呼喊而是留痕——人介入过的工作，智能体不能单方面否决或收回。谁决定
 *    的、批注是什么，在悬停说明与详情面板里。
 */
export function ApprovalMarkPending({ title, className, ...rest }: HTMLAttributes<HTMLSpanElement>) {
  return (
    <span
      {...rest}
      title={title}
      className={cn(MARK_CLASS, 'exp-card-mark-awaiting rounded-full bg-surface text-status-warning ring-2 ring-status-warning', className)}
    >
      <Hand aria-hidden className="h-4 w-4" strokeWidth={2.5} />
      <span className="sr-only">审批（等人批准）</span>
    </span>
  )
}

/** 人已批准：灰色的留痕。 */
export function ApprovalMarkApproved({ title, className, ...rest }: HTMLAttributes<HTMLSpanElement>) {
  return (
    <span {...rest} title={title} className={cn(MARK_CLASS, 'text-text-secondary', className)}>
      <UserRoundCheck aria-hidden className="h-full w-full" strokeWidth={2} />
      <span className="sr-only">审批（人已批准）</span>
    </span>
  )
}

/** 人已驳回：灰色的留痕。 */
export function ApprovalMarkRejected({ title, className, ...rest }: HTMLAttributes<HTMLSpanElement>) {
  return (
    <span {...rest} title={title} className={cn(MARK_CLASS, 'text-text-secondary', className)}>
      <UserRoundX aria-hidden className="h-full w-full" strokeWidth={2} />
      <span className="sr-only">审批（人已驳回）</span>
    </span>
  )
}
