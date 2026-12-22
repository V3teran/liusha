import { describe, expect, it } from 'vitest'
import type { Message, TimelineEventMeta } from '@/api/types'
import { anchorSeq, authorLabel, isMessageAnchor, linkCitations } from './citations'

describe('linkCitations', () => {
  const names = new Map<number, string>([[18, '执行者'], [4, 'alice[ops]']])

  it('把出处标注换成指向原消息的链接，作者名里的方括号换成全角', () => {
    expect(linkCitations('导出 126 条。〔#18〕', (seq) => names.get(seq))).toBe(`导出 126 条。[［执行者］](#msg-18 '定位到出处')`)
    expect(linkCitations('〔#4〕', (seq) => names.get(seq))).toBe(`[［alice［ops］］](#msg-4 '定位到出处')`)
  })

  it('认不出的序号原样留着；没有标注时不改动正文', () => {
    expect(linkCitations('〔#7〕', () => undefined)).toBe('〔#7〕')
    expect(linkCitations('没有出处的回答。', (seq) => names.get(seq))).toBe('没有出处的回答。')
  })

  it('锚点只认自己的写法', () => {
    expect(isMessageAnchor('#msg-12')).toBe(true)
    expect(anchorSeq('#msg-12')).toBe(12)
    expect(isMessageAnchor('#section')).toBe(false)
    expect(isMessageAnchor('https://example/#msg-12')).toBe(false)
  })
})

describe('authorLabel', () => {
  const names = new Map([['executor', '执行者'], ['monitor', '监察者'], ['assistant', '助手']])
  const msg = (partial: Partial<Message>): Message => (
    { seq: 1, conversation_id: 'c', role: 'user', kind: 'message', content: '', metadata: null, created_at: '', ...partial }
  )
  const event = (meta: Record<string, unknown>) => msg({ kind: 'event', metadata: meta as unknown as TimelineEventMeta })

  it('人发的消息按记下的账号署名：自己发的写「你」，没记账号的不按当前登录人认领', () => {
    expect(authorLabel(msg({ metadata: { actor: 'alice' } as TimelineEventMeta }), names, 'alice')).toBe('你')
    expect(authorLabel(msg({ metadata: { actor: 'bob' } as TimelineEventMeta }), names, 'alice')).toBe('bob')
    expect(authorLabel(msg({}), names, 'alice')).toBe('未知作者')
    expect(authorLabel(event({ kind: 'discussion', actor: 'alice' }), names, 'alice')).toBe('你')
    expect(authorLabel(event({ kind: 'discussion' }), names, 'alice')).toBe('未知作者')
  })

  it('工作成员与助手留下的按名册里的显示名；过程事件也认得出是谁的；缺了 agent_name 才是未知作者', () => {
    expect(authorLabel(event({ kind: 'reasoning', agent_name: 'executor' }), names, 'alice')).toBe('执行者')
    expect(authorLabel(event({ kind: 'tool_call', agent_name: 'executor' }), names, 'alice')).toBe('执行者')
    expect(authorLabel(event({ kind: 'tool_result', agent_name: 'executor' }), names, 'alice')).toBe('执行者')
    expect(authorLabel(event({ kind: 'step', agent_name: 'executor' }), names, 'alice')).toBe('执行者')
    expect(authorLabel(event({ kind: 'finding', agent_name: 'monitor' }), names, 'alice')).toBe('监察者')
    expect(authorLabel(msg({ role: 'assistant', content: '答' }), names, 'alice')).toBe('助手')
    // 名册里没有的成员按出厂叫法
    expect(authorLabel(event({ kind: 'reasoning', agent_name: 'planner' }), names, 'alice')).toBe('规划')
    expect(authorLabel(event({ kind: 'reasoning' }), names, 'alice')).toBe('未知作者')
  })

  it('系统落下的记录不属于任何成员：任务状态、提示、引导的回执、审批都写「系统」', () => {
    expect(authorLabel(event({ kind: 'task_status', status: 'completed' }), names, 'alice')).toBe('系统')
    expect(authorLabel(event({ kind: 'notice' }), names, 'alice')).toBe('系统')
    expect(authorLabel(event({ kind: 'steering' }), names, 'alice')).toBe('系统')
    expect(authorLabel(event({ kind: 'approval' }), names, 'alice')).toBe('系统')
  })
})
