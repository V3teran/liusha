import { describe, expect, it } from 'vitest'
import type { Message } from '@/api/types'
import { topicIndex } from './DiscussionTopic'

const base = { conversation_id: 'c', created_at: '', content: '' }
const user = (seq: number, content: string, mentions?: string[]): Message =>
  ({ seq, role: 'user', kind: 'message', ...base, content, metadata: mentions ? { mentions } : null }) as Message
const discussion = (seq: number, replyTo: number, content = '回复'): Message =>
  ({ seq, role: 'user', kind: 'event', ...base, content, metadata: { kind: 'discussion', reply_to: replyTo, actor: 'alice' } }) as Message
const speech = (seq: number, agent: string, content: string, extra: Record<string, unknown> = {}): Message =>
  ({ seq, role: 'assistant', kind: 'event', ...base, content, metadata: { kind: 'discussion', agent_name: agent, ...extra } }) as Message
const respond = (seq: number, agent: string, replyTo: number, text: string): Message =>
  ({ seq, role: 'assistant', kind: 'event', ...base, metadata: { kind: 'reasoning', agent_name: agent, reply_to: replyTo, text } }) as Message
const assistantReply = (seq: number, replyTo: number, content: string): Message =>
  ({ seq, role: 'assistant', kind: 'message', ...base, content, metadata: { reply_to: replyTo } }) as Message

describe('话题索引', () => {
  it('被点名的那条消息下串起：成员的回应轮、助手的回答、群主的讨论回复', () => {
    const index = topicIndex([
      user(1, '@规划者 为什么先测登录页', ['planner']),
      respond(2, 'planner', 1, '按目标，登录页是第一项'),
      assistantReply(3, 1, '还没有开始'),
      discussion(4, 1, '明白了'),
      user(5, '开始下一条'),
    ])
    expect(index.threads.get(1)).toEqual([1, 2, 3, 4])
    expect(index.roots.get(3)).toBe(1)
    expect(index.threads.has(5)).toBe(false)
  })

  it('成员的发言与求答是话题的根：对它的回复串在下面，几层回复都归到同一个根', () => {
    const index = topicIndex([
      speech(1, 'executor', '换不换入口？', { ask: { state: 'waiting' } }),
      respond(2, 'planner', 1, '换入口'),
      discussion(3, 2, '同意规划者的'),
      discussion(4, 1, '先跳过验证码'),
    ])
    expect(index.threads.get(1)).toEqual([1, 2, 3, 4])
    expect(index.roots.get(3)).toBe(1)
  })

  it('过程事件与任务状态不进话题；指向后面消息的 reply_to 不算', () => {
    const index = topicIndex([
      discussion(1, 9, '指向还不存在的消息'),
      { seq: 2, role: 'assistant', kind: 'event', ...base, metadata: { kind: 'tool_call', agent_name: 'executor', tool_name: 'x' } } as Message,
      { seq: 3, role: 'assistant', kind: 'event', ...base, content: '任务已开始', metadata: { kind: 'task_status', status: 'started' } } as Message,
    ])
    expect([...index.threads.keys()]).toEqual([])
    expect(index.roots.get(1)).toBe(1)
  })
})
