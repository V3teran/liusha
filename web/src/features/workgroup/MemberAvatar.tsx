import { agentProfile } from '@/lib/agentColor'

/** 群成员的头像：身份色环里的一个图标，名册、@ 选择器与成员列表同一种。 */
export function MemberAvatar({ code, className = 'h-8 w-8' }: { code: string; className?: string }) {
  const profile = agentProfile(code)
  const Icon = profile.icon
  return (
    <span
      className={`flex shrink-0 items-center justify-center rounded-full ${className}`}
      style={{ color: profile.accent, background: profile.soft }}
    >
      <Icon aria-hidden className="h-4 w-4" />
    </span>
  )
}
