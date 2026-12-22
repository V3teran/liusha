import { del, get, put } from './client'

export interface WorkgroupMember {
  code: 'planner' | 'executor' | 'evaluator' | 'monitor'
  name: string
  description: string
}

export interface Announcement {
  version: number
  content: string
  actor: string
  created_at: string
  deleted: boolean
}

export interface Workgroup {
  owner: string | null
  // 群主的职责：固定的产品定义，与助手看到的名册同一句（成员抽屉里群主那一行读它，前端不另存一份）。
  owner_duty: string
  can_manage: boolean
  members: WorkgroupMember[] // 四个工作成员，取自智能体的生效配置；助手不在其中（它不是可配置的智能体）
  announcement: Announcement | null
  // 删除公告也产生版本，下一次发布不能退回 0。
  version: number
}

function conversationPath(id: string) {
  return `/conversations/${encodeURIComponent(id)}`
}

export function getWorkgroup(id: string) {
  return get<Workgroup>(`${conversationPath(id)}/workgroup`)
}

export function getAnnouncementHistory(id: string) {
  return get<{ items: Announcement[] }>(`${conversationPath(id)}/announcement/history`)
}

export function putAnnouncement(id: string, content: string, version: number) {
  return put<{ version: number }>(`${conversationPath(id)}/announcement`, { content, version })
}

export function deleteAnnouncement(id: string, version: number) {
  return del<{ version: number }>(`${conversationPath(id)}/announcement?version=${version}`)
}
