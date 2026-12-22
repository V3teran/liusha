import type { ReactNode } from 'react'
import { agentProfile } from '@/lib/agentColor'

// 卡内领头标题的字号字重（智能体卡的身份行与人的指令块「指令」同一个）。
export const TITLE_CLASS = 'text-xs font-semibold'

// 身份行上的元信息小标签（轮数、用量、耗时、助手回答用的模型）：只有这一种写法。
export const chipClass = 'rounded-md bg-surface-2 px-1.5 py-0.5 text-xs tabular-nums text-text-secondary'

/**
 * 智能体卡的身份行：谁（身份色，与卡外头像同色）在做什么（弱化在名字之后），后面跟元信息小标签。
 * 不带外边距，它与下方内容的间隔由排它的容器给。
 */
export function CardHeader({ agentName, displayName, activity, extras }: { agentName?: string; displayName?: string; activity: string; extras?: ReactNode })  {
  const profile = agentProfile(agentName)
  return (
    <div className="flex flex-wrap items-center gap-1.5">
      {profile.label && (
        <span className={TITLE_CLASS} style={{ color: profile.accent }}>
          {displayName || profile.label}
        </span>
      )}
      <span className="text-xs font-medium text-text-secondary">{activity}</span>
      {extras}
    </div>
  )
}
