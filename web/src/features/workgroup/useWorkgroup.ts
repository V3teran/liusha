import { createContext, useContext } from 'react'
import type { Workgroup, WorkgroupMember } from '@/api/workgroup'

export type WorkgroupPanel = 'members' | 'announcement'

/** 群里可被提及、可发言的成员：助手加四个工作智能体（普通会话只有助手）。 */
export type Member = { code: string; name: string; description: string }

// 助手不是可配置的智能体，名册里它的代码、名字与职责写在这一处：普通会话与工作群都由它回答问题，新对话
// 还没有会话可查时成员选择器也读它。这与服务端 internal/assistant 里助手的角色说明是同一份身份——那边的
// 测试逐字核对，改这里要一起改。
export const ASSISTANT_MEMBER: Member = {
  code: 'assistant',
  name: '助手',
  description: '回答问题、介绍成员、总结群里的公开记录；不参与任务执行，也不代替人做决定。',
}

// 详情页统一取数。历史消息与输入框只读当前会话的成员，不各自请求，也不猜群主。
export const WorkgroupContext = createContext<{ id: string; group: Workgroup } | null>(null)
const empty: readonly WorkgroupMember[] = []

function useCurrentGroup(id: string | null | undefined) {
  const current = useContext(WorkgroupContext)
  return current && current.id === id ? current.group : null
}

export function useWorkgroupRoster(id: string | null | undefined): readonly WorkgroupMember[] {
  return useCurrentGroup(id)?.members ?? empty
}

export function useWorkgroupOwner(id: string | null | undefined): string | null {
  return useCurrentGroup(id)?.owner ?? null
}

/** 名册里的全体成员（助手在前），供 @ 选择器、成员抽屉这类不分工作群与普通会话的地方使用。 */
export function useMembers(id: string | null | undefined): readonly Member[] {
  return [ASSISTANT_MEMBER, ...useWorkgroupRoster(id)]
}
