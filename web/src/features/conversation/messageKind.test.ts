import { describe, expect, it } from 'vitest'
import type { Message } from '@/api/types'
import { classifyMessage, isRespondRound, isRoundProcess, messageCategory, messagePreview } from './messageKind'

// 时间线卡片的元数据在测试里只关心 kind（TimelineEventMeta 其余字段与分类无关）；
// 整条消息经 as 绕开全字段构造——分类只读 kind / role / withdrawn 等少量键。
function msg(partial: Record<string, unknown>): Message {
  return {
    id: 'm1',
    seq: 1,
    role: 'assistant',
    kind: 'event',
    content: '',
    metadata: {},
    ...partial,
  } as unknown as Message
}

describe('classifyMessage 时间线卡片分类', () => {
  it('kind=message 按角色分 user / assistant', () => {
    expect(classifyMessage(msg({ kind: 'message', role: 'user' }))).toBe('user')
    expect(classifyMessage(msg({ kind: 'message', role: 'assistant' }))).toBe('assistant')
  })

  it('无元数据的事件归 unknown', () => {
    expect(classifyMessage(msg({ metadata: undefined }))).toBe('unknown')
  })

  it('讨论按角色分 discussion / speech（工作成员发言的 role 是 assistant，作者是元数据）', () => {
    expect(classifyMessage(msg({ metadata: { kind: 'discussion' }, role: 'user' }))).toBe('discussion')
    expect(
      classifyMessage(msg({ metadata: { kind: 'discussion', agent_name: '执行者' }, role: 'assistant' })),
    ).toBe('speech')
  })

  it('系统落下的记录各归其类', () => {
    for (const [kind, tag] of [
      ['announcement', 'announcement'],
      ['notice', 'notice'],
      ['reasoning', 'reasoning'],
      ['step', 'step'],
      ['task_status', 'task-status'],
      ['steering', 'steering'],
      ['finding', 'finding'],
      ['approval', 'approval'],
      ['tool_call', 'tool-call'],
      ['tool_result', 'tool-result'],
    ] as const) {
      expect(classifyMessage(msg({ metadata: { kind } }))).toBe(tag)
    }
  })

  it('认不出的元数据归 unknown', () => {
    expect(classifyMessage(msg({ metadata: { kind: '别的' } }))).toBe('unknown')
  })
})

describe('isRoundProcess 与 isRespondRound', () => {
  it('一步与工具过程归轮内', () => {
    for (const tag of ['step', 'tool-call', 'tool-result'] as const) {
      expect(isRoundProcess(tag)).toBe(true)
    }
    expect(isRoundProcess('reasoning')).toBe(false)
  })

  it('带 reply_to 的 reasoning 是回应轮', () => {
    expect(isRespondRound(msg({ metadata: { kind: 'reasoning', reply_to: 3 } }))).toBe(true)
    expect(isRespondRound(msg({ metadata: { kind: 'reasoning' } }))).toBe(false)
  })
})

describe('messageCategory 与 messagePreview', () => {
  it('类别照实际怎么处理的写', () => {
    expect(messageCategory(msg({ metadata: { kind: 'finding' } }))).toBe('正式结果')
    expect(messageCategory(msg({ metadata: { kind: 'reasoning' } }))).toBe('工作记录')
    expect(messageCategory(msg({ metadata: { kind: 'reasoning', reply_to: 1 } }))).toBe('回应')
    expect(messageCategory(msg({ metadata: { kind: 'discussion' }, role: 'user' }))).toBe('讨论')
    expect(
      messageCategory(msg({ metadata: { kind: 'discussion', ask: true, agent_name: '执行者' }, role: 'assistant' })),
    ).toBe('求答')
    expect(
      messageCategory(msg({ metadata: { kind: 'discussion', agent_name: '执行者' }, role: 'assistant' })),
    ).toBe('发言')
    expect(messageCategory(msg({ kind: 'message', role: 'user' }))).toBe('消息')
    expect(messageCategory(msg({ kind: 'message', role: 'assistant' }))).toBe('答复')
    expect(messageCategory(msg({ metadata: { kind: 'task_status' } }))).toBe('任务状态')
    expect(messageCategory(msg({ metadata: { kind: 'notice' } }))).toBe('系统记录')
    expect(messageCategory(msg({ metadata: { kind: '别的' } }))).toBe('系统记录')
  })

  it('messagePreview：撤回不再取旧内容；finding/reasoning 取摘要；普通取正文或附件名', () => {
    expect(messagePreview(msg({ metadata: { withdrawn: true, summary: '旧结果' } }))).toBe('消息已撤回')
    expect(messagePreview(msg({ metadata: { kind: 'finding', summary: 'SQL 注入坐实' } }))).toBe('SQL 注入坐实')
    expect(messagePreview(msg({ metadata: { kind: 'reasoning', text: '轮结论' } }))).toBe('轮结论')
    expect(messagePreview(msg({ kind: 'message', role: 'user', content: '正文' }))).toBe('正文')
    expect(
      messagePreview(msg({ kind: 'message', role: 'user', content: '', metadata: { attachments: [{ name: 'a.pdf' }] } })),
    ).toBe('a.pdf')
    expect(messagePreview(msg({ kind: 'message', role: 'assistant', content: '' }))).toBe('')
  })
})
