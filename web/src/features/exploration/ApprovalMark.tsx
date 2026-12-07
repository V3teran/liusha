import type { HTMLAttributes } from 'react'
import { Hand } from 'lucide-react'
import { cn } from '@/lib/utils'
import { APPROVAL_ACCENT, type ApprovalMarkState } from './kindTheme'

/** 角标的共同形制：骑在卡片右上角上（定位见 exploration.css 的 .exp-card-mark），线索的脚印同此 */
const MARK_CLASS = 'exp-card-mark inline-flex h-6 w-6 flex-shrink-0 items-center justify-center rounded-full bg-surface'

/** 三态各给读屏一句话：看图的人靠颜色分辨，读屏读不到颜色。 */
const MARK_LABEL: Record<ApprovalMarkState, string> = {
  pending: '审批（等人批准）',
  approved: '审批（人已批准）',
  rejected: '审批（人已驳回）',
}

/**
 * 审批标记：这个节点上有一件事要人拍板，或人已经拍过板。与线索的脚印是同一套语法——图上只认
 * 这一种标记，是哪一态看颜色（APPROVAL_ACCENT：黄 = 等人批准，绿 = 人已批准，红 = 人已驳回），
 * 卡片的描边与标记同色。线索只落在事实观察上，审批只落在动作与假设上，两个标记不会同时出现。
 *
 * 图形是一只手掌——停，先等人。等人批准的那一枚是图上唯一一件请看图的人处理的事，所以它不随
 * 卡片退去：点选了别的节点，无关节点的卡片与别的角标一起退到背景，它还留在原处
 * （exploration.css 的 .exp-card-mark-awaiting）。人决定之后不再是呼喊而是留痕——人介入过的工作，
 * 智能体不能单方面否决或收回。谁决定的、批注是什么，在悬停说明与详情面板里。
 */
export function ApprovalMark({
  state,
  title,
  className,
  ...rest
}: { state: ApprovalMarkState } & HTMLAttributes<HTMLSpanElement>) {
  const accent = APPROVAL_ACCENT[state]
  return (
    <span
      {...rest}
      title={title}
      data-approval={state}
      className={cn(MARK_CLASS, state === 'pending' && 'exp-card-mark-awaiting', className)}
      style={{ color: accent, boxShadow: `0 0 0 2px ${accent}` }}
    >
      <Hand aria-hidden className="h-4 w-4" strokeWidth={2.5} />
      <span className="sr-only">{MARK_LABEL[state]}</span>
    </span>
  )
}
