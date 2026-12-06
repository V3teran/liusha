import type { HTMLAttributes } from 'react'
import { Footprints } from 'lucide-react'
import { cn } from '@/lib/utils'
import { LEAD_ACCENT, PURSUES_ACCENT } from './kindTheme'

/**
 * 线索标记：执行者踩通、还没走到结论的路径，是图上最该一眼认出的东西。
 *
 * 一串实心脚印，骑在卡片右上角上（卡片的描边见 exploration.css 的 .exp-card-lead，角标的
 * 定位见那里的 .exp-card-mark）。
 * 右上角在线索卡上是空的：线索只会是事实观察，事实不带优先级。脚印与描边都取线索自己的
 * 颜色（LEAD_ACCENT）。不靠给卡片底色染色——观测本来就是淡蓝底，换一种淡底色远看仍像一张
 * 颜色略有不同的观测卡。图例里的样例就是卡片上的实物。
 */
export function LeadMark({ title, className, ...rest }: HTMLAttributes<HTMLSpanElement>) {
  return (
    <span {...rest} title={title} className={cn('exp-card-mark inline-flex h-6 w-6 flex-shrink-0 items-center justify-center', className)}>
      <Footprints aria-hidden fill="currentColor" className="h-full w-full" strokeWidth={2} style={{ color: LEAD_ACCENT }} />
      <span className="sr-only">线索</span>
    </span>
  )
}

/**
 * 跟进中的线索：动作认领了它、正在沿它走。脚印与描边换成跟进连线的青色——线表达关系，
 * 标记跟着线走：看见青脚印就知道这条线索此刻正被哪个动作推进。
 */
export function LeadMarkActive({ title, className, ...rest }: HTMLAttributes<HTMLSpanElement>) {
  return (
    <span {...rest} title={title} className={cn('exp-card-mark inline-flex h-6 w-6 flex-shrink-0 items-center justify-center', className)}>
      <Footprints aria-hidden fill="currentColor" className="h-full w-full" strokeWidth={2} style={{ color: PURSUES_ACCENT }} />
      <span className="sr-only">线索（跟进中）</span>
    </span>
  )
}

/**
 * 已走过的线索：被动作认领推进过、随后关闭（图上有认领它的 pursues 边连着）。脚印保留但
 * 从线索的暖橙换成灰色（--text-secondary）——它不再是「还没走到头」的呼喊，而是「这条路
 * 走过了」的留痕；描边同款换灰。没有认领边就关闭的线索（不值得走，或已被别的动作覆盖）没
 * 有标记，类别与理由在详情面板。
 */
export function LeadMarkFollowed({ title, className, ...rest }: HTMLAttributes<HTMLSpanElement>) {
  return (
    <span
      {...rest}
      title={title}
      className={cn('exp-card-mark inline-flex h-6 w-6 flex-shrink-0 items-center justify-center text-text-secondary', className)}
    >
      <Footprints aria-hidden fill="currentColor" className="h-full w-full" strokeWidth={2} />
      <span className="sr-only">线索（已走过）</span>
    </span>
  )
}
