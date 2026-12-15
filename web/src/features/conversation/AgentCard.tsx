import type { ReactNode } from 'react'
import { clockTime, fullTime } from '@/lib/format'
import { agentProfile } from '@/lib/agentColor'
import { CopyButton } from '@/components/CopyButton'

interface AgentCardProps {
  agentName?: string
  createdAt?: string
  copied?: boolean
  /** 复制这张卡的正文；不给即没有可复制的（如一轮的过程） */
  onCopy?: () => void
  children: ReactNode
}

/**
 * 智能体的一张卡：头像（身份色）+ 气泡正文 + 气泡下的元信息（时间、复制，常亮）。卡不可交互，
 * 不带悬停效果。
 */
export function AgentCard({
  agentName,
  createdAt,
  copied = false,
  onCopy,
  children,
}: AgentCardProps) {
  const profile = agentProfile(agentName)
  const Icon = profile.icon
  const showFooter = !!createdAt || !!onCopy

  return (
    <div data-card="agent" className="flex justify-start pb-6 animate-slide-up">
      <div className="flex w-full max-w-4xl flex-col">
        {/* 主体：头像 + 内容气泡 */}
        <div className="flex gap-3">
          {/* 智能体头像：色环 + 图标。28/16 对齐全站紧凑身份位
              （会话列表操作钮、配置页身份 chip），对话流是高密度时间线，
              头像要能认人但不与正文争宽度。它是装饰：每张卡内都有「执行 推理」这样的文字身份行，
              头像再念一遍是重复播报。 */}
          <div
            aria-hidden
            className="flex h-7 w-7 flex-shrink-0 items-center justify-center rounded-full ring-1 ring-inset"
            style={{
              color: profile.accent,
              background: profile.soft,
              // @ts-ignore - CSS custom property
              '--tw-ring-color': `color-mix(in srgb, ${profile.accent} 25%, transparent)`,
            } as React.CSSProperties}
          >
            <Icon className="h-4 w-4" />
          </div>

          {/* 内容气泡 */}
          <div className="min-w-0 flex-1 rounded-xl rounded-tl-md bg-surface px-4 py-3">{children}</div>
        </div>

        {/* 元信息：时间戳 + 操作（常亮——渐进披露的悬停成本是"看不到有操作存在"）。
            ml-10 = 头像 28px + gap 12px，与气泡左缘对齐。 */}
        {showFooter && (
          <div className="ml-10 mt-1.5 flex items-center gap-2">
            {createdAt && (
              <time
                className="px-1 text-xs text-text-tertiary tabular-nums"
                dateTime={createdAt}
                title={fullTime(createdAt)}
              >
                {clockTime(createdAt)}
              </time>
            )}
            {onCopy && <CopyButton copied={copied} onClick={onCopy} size="sm" />}
          </div>
        )}
      </div>
    </div>
  )
}
