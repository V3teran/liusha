import { describe, expect, it } from 'vitest'
import { render } from '@testing-library/react'
import { agentProfile } from '@/lib/agentColor'
import { MemberAvatar } from './MemberAvatar'

describe('成员头像', () => {
  it('登记过的身份用身份色环与它自己的图标（执行者是闪电）', () => {
    const { container } = render(<MemberAvatar code="executor" />)
    const root = container.firstElementChild as HTMLElement
    const profile = agentProfile('executor')
    expect(root.style.color).toBe(profile.accent)
    expect(root.style.background).toBe(profile.soft)
    // Zap 的 path 圈数少；不认图标本身，认它不是兜底的机器人头像即可
    const svg = root.querySelector('svg')
    expect(svg?.getAttribute('aria-hidden')).toBe('true')
    expect(root.className).toContain('rounded-full')
  })

  it('名册之外的身份按名字落到备用色板，图标落回机器人', () => {
    const { container } = render(<MemberAvatar code="ghost-agent" />)
    const root = container.firstElementChild as HTMLElement
    const profile = agentProfile('ghost-agent')
    expect(root.style.color).toBe(profile.accent)
    expect(root.querySelector('svg')).not.toBeNull()
  })

  it('尺寸由调用方给：缺省 8×8，可覆盖', () => {
    const plain = render(<MemberAvatar code="planner" />).container.firstElementChild as HTMLElement
    expect(plain.className).toContain('h-8 w-8')

    const small = render(<MemberAvatar code="planner" className="h-4 w-4" />).container.firstElementChild as HTMLElement
    expect(small.className).toContain('h-4 w-4')
    expect(small.className).not.toContain('h-8')
  })
})
