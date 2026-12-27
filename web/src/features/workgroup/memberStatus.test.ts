import { describe, expect, it } from 'vitest'
import type { Message } from '@/api/types'
import { agentsAtWork, memberStatus, type MemberActivity } from './memberStatus'

const none: ReadonlySet<string> = new Set()
const activity = (over: Partial<MemberActivity> = {}): MemberActivity => ({ task: 'running', working: none, awaiting: none, answering: false, ...over })

// 每个状态都有可核实的依据，先后即优先级。
describe('memberStatus', () => {
  it('任务在进行中：有审批等人决定的最先说，其次是在途工作，都没有才是待命', () => {
    expect(memberStatus('executor', activity({ awaiting: new Set(['executor']) }))).toBe('awaiting_approval')
    expect(memberStatus('executor', activity({ working: new Set(['executor']) }))).toBe('working')
    expect(memberStatus('planner', activity({ working: new Set(['executor']) }))).toBe('idle')
  })

  it('暂停与结束对全体工作成员成立，压过在途工作与等待审批', () => {
    expect(memberStatus('executor', activity({ task: 'paused', working: new Set(['executor']), awaiting: new Set(['executor']) }))).toBe('paused')
    expect(memberStatus('monitor', activity({ task: 'ended', working: new Set(['monitor']) }))).toBe('ended')
  })

  it('不知道任务的处境时不猜：不因为手上没有在途工作就写待命', () => {
    expect(memberStatus('planner', activity({ task: 'unknown' }))).toBe('unknown')
  })

  it('助手不受任务暂停、结束影响：回答时在工作，其余时候待命', () => {
    expect(memberStatus('assistant', activity({ task: 'paused', answering: true }))).toBe('working')
    expect(memberStatus('assistant', activity({ task: 'ended' }))).toBe('idle')
  })
})

describe('agentsAtWork', () => {
  const base = { conversation_id: 'c', created_at: '', content: '' }
  const step = (seq: number, agent: string, round: string): Message =>
    ({ ...base, seq, role: 'assistant', kind: 'event', content: '先看看', metadata: { kind: 'step', agent_name: agent, round_id: round, step_id: `s${seq}` } }) as Message
  const done = (seq: number, agent: string, round: string): Message =>
    ({ ...base, seq, role: 'assistant', kind: 'event', content: '结论', metadata: { kind: 'reasoning', agent_name: agent, round_id: round } }) as Message
  const call = (seq: number, agent: string, round: string): Message =>
    ({ ...base, seq, role: 'assistant', kind: 'event', metadata: { kind: 'tool_call', agent_name: agent, round_id: round, tool_name: 'graph_read', call_id: `c${seq}` } }) as Message
  const result = (seq: number, agent: string, round: string, call_id: string): Message =>
    ({ ...base, seq, role: 'assistant', kind: 'event', metadata: { kind: 'tool_result', agent_name: agent, round_id: round, tool_name: 'graph_read', call_id } }) as Message

  it('有终稿后，缺失的调用结果或迟到的调用通知都不能让成员重新变成工作中', () => {
    expect([...agentsAtWork([call(1, 'planner', 'r1'), done(2, 'planner', 'r1'), call(3, 'planner', 'r1')], [])]).toEqual([])
  })

  it('在途工作 = 没出终稿的轮 + 执行中的工具调用 + 正在输出的那一道；出了终稿的不算', () => {
    const messages = [
      step(1, 'planner', 'r1'), done(2, 'planner', 'r1'), // 这一轮已经出终稿
      step(3, 'executor', 'r2'),                            // 还没出终稿的轮
      call(4, 'evaluator', 'r3'), result(5, 'evaluator', 'r3', 'c4'), // 已经配上的调用
      call(6, 'monitor', 'r4'),                             // 执行中的调用
    ]
    // 评估者的那一轮有了工具调用、还没出结论：同样算在途
    expect([...agentsAtWork(messages, ['assistant:u1'])].sort()).toEqual(['assistant', 'evaluator', 'executor', 'monitor'])
  })
})
