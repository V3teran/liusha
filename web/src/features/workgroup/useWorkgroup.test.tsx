import { describe, expect, it } from 'vitest'
import { renderHook } from '@testing-library/react'
import type { ReactNode } from 'react'
import type { Workgroup } from '@/api/workgroup'
import { ASSISTANT_MEMBER, WorkgroupContext, useMembers, useWorkgroupOwner, useWorkgroupRoster } from './useWorkgroup'

const group = (over: Partial<Workgroup> = {}): Workgroup =>
  ({
    owner: 'admin',
    owner_duty: '群主下发任务、做决定。',
    can_manage: true,
    members: [
      { code: 'planner', name: '规划者', description: '负责规划' },
      { code: 'executor', name: '执行者', description: '负责执行' },
    ],
    announcement: null,
    version: 0,
    ...over,
  }) as Workgroup

function wrapperFor(id: string | null, g: Workgroup | null) {
  const value = id && g ? { id, group: g } : null
  return ({ children }: { children: ReactNode }) => <WorkgroupContext.Provider value={value}>{children}</WorkgroupContext.Provider>
}

describe('useWorkgroup 工作群上下文', () => {
  it('助手不是可配置的智能体：它的代码、名字与职责写在这一处', () => {
    expect(ASSISTANT_MEMBER.code).toBe('assistant')
    expect(ASSISTANT_MEMBER.name).toBe('助手')
    expect(ASSISTANT_MEMBER.description).not.toBe('')
  })

  it('上下文里是本会话的工作群：名册与群主取自它', () => {
    const g = group()
    const roster = renderHook(() => useWorkgroupRoster('c-1'), { wrapper: wrapperFor('c-1', g) }).result.current
    expect(roster.map((m) => m.code)).toEqual(['planner', 'executor'])
    expect(renderHook(() => useWorkgroupOwner('c-1'), { wrapper: wrapperFor('c-1', g) }).result.current).toBe('admin')
  })

  it('上下文里是别的会话（或没有上下文）：名册为空、没有群主，不借用别人的', () => {
    const g = group()
    expect(renderHook(() => useWorkgroupRoster('c-2'), { wrapper: wrapperFor('c-1', g) }).result.current).toEqual([])
    expect(renderHook(() => useWorkgroupOwner('c-2'), { wrapper: wrapperFor('c-1', g) }).result.current).toBeNull()
    expect(renderHook(() => useWorkgroupRoster('c-1'), { wrapper: wrapperFor(null, null) }).result.current).toEqual([])
    expect(renderHook(() => useWorkgroupOwner('c-1'), { wrapper: wrapperFor(null, null) }).result.current).toBeNull()
  })

  it('全体成员：助手排在前，工作群成员跟在后面；普通会话（名册为空）只有助手', () => {
    const g = group()
    const all = renderHook(() => useMembers('c-1'), { wrapper: wrapperFor('c-1', g) }).result.current
    expect(all[0]).toBe(ASSISTANT_MEMBER)
    expect(all.map((m) => m.name)).toEqual(['助手', '规划者', '执行者'])

    const plain = renderHook(() => useMembers('c-1'), { wrapper: wrapperFor('c-1', group({ members: [] })) }).result.current
    expect(plain).toEqual([ASSISTANT_MEMBER])
  })
})
