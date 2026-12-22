import { beforeEach, describe, expect, it } from 'vitest'
import { useConversationStore } from './conversation'
import type { Message, TimelineEventMeta } from '@/api/types'

const msg = (seq: number): Message => ({
  seq: seq,
  conversation_id: 'c1',
  role: 'assistant',
  kind: 'event',
  content: '',
  metadata: null,
  created_at: '2026-06-10T00:00:00Z',
})

const reasoningFinal = (seq: number, agent: string): Message => ({
  ...msg(seq),
  role: 'assistant',
  metadata: { kind: 'reasoning', agent_name: agent } as TimelineEventMeta,
})

describe('conversation store', () => {
  beforeEach(() => useConversationStore.getState().reset())

  it('按 seq 升序插入', () => {
    const s = useConversationStore.getState()
    s.ingest(msg(3))
    s.ingest(msg(1))
    s.ingest(msg(2))
    expect(useConversationStore.getState().messages.map((m) => m.seq)).toEqual([1, 2, 3])
  })

  it('seq 去重（重连补历史与实时重叠）', () => {
    const s = useConversationStore.getState()
    s.ingest(msg(1))
    s.ingest(msg(1))
    expect(useConversationStore.getState().messages).toHaveLength(1)
  })

  it('lastSeq 反映最大 seq', () => {
    const s = useConversationStore.getState()
    s.ingest(msg(5))
    s.ingest(msg(2))
    expect(useConversationStore.getState().lastSeq).toBe(5)
  })

  it('reset 清空', () => {
    const s = useConversationStore.getState()
    s.ingest(msg(1))
    s.appendLiveDelta('x', 'planner')
    s.reset()
    const state = useConversationStore.getState()
    expect(state.messages).toHaveLength(0)
    expect(state.lastSeq).toBe(0)
    expect(state.liveStreams).toEqual({})
    expect(state.liveOrder).toEqual([])
  })

  it('增量按 agent 分道累积，互不串道', () => {
    const s = useConversationStore.getState()
    s.appendLiveDelta('规划', 'planner')
    s.appendLiveDelta('执行', 'executor')
    s.appendLiveDelta('再规划', 'planner')
    const state = useConversationStore.getState()
    expect(state.liveStreams).toEqual({
      planner: { thinking: '', text: '规划再规划' },
      executor: { thinking: '', text: '执行' },
    })
    expect(state.liveOrder).toEqual(['planner', 'executor'])
  })

  it('无 agent_name 归 assistant 道', () => {
    const s = useConversationStore.getState()
    s.appendLiveDelta('你好', undefined)
    expect(useConversationStore.getState().liveStreams).toEqual({
      assistant: { thinking: '', text: '你好' },
    })
  })

  it('agent 推理终态只清该 agent 的道，其余道保留', () => {
    const s = useConversationStore.getState()
    s.appendLiveDelta('规划', 'planner')
    s.appendLiveDelta('执行', 'executor')
    s.ingest(reasoningFinal(2, 'executor'))
    const state = useConversationStore.getState()
    expect(state.liveStreams).toEqual({ planner: { thinking: '', text: '规划' } })
    expect(state.liveOrder).toEqual(['planner'])
  })

  // 落定的一步同样清该 agent 的道：那一步流式过的内容已作为这条消息落库，换由它在轮卡里呈现
  it('agent 落定的一步清该 agent 的道', () => {
    const s = useConversationStore.getState()
    s.appendLiveDelta('先看入口', 'executor')
    s.ingest({ ...reasoningFinal(3, 'executor'), metadata: { kind: 'step', agent_name: 'executor' } as TimelineEventMeta })
    expect(useConversationStore.getState().liveStreams).toEqual({})
  })

  it('assistant 完整消息清助手的那一道', () => {
    const s = useConversationStore.getState()
    s.appendLiveDelta('回答', undefined)
    s.appendLiveDelta('思考', 'planner')
    s.ingest({ ...msg(2), role: 'assistant', kind: 'message', content: '回答全文' })
    const state = useConversationStore.getState()
    expect(state.liveStreams).toEqual({ planner: { thinking: '', text: '思考' } })
  })

  it('补历史的终态消息同样清道（重连场景）', () => {
    const s = useConversationStore.getState()
    s.appendLiveDelta('推理', 'evaluator')
    // 断线重连后补历史：终态消息经 ingest 到达
    s.ingest(reasoningFinal(1, 'evaluator'))
    expect(useConversationStore.getState().liveStreams).toEqual({})
  })

  // ── 双通道（thinking / text）──

  it('thinking 与 text 分通道累积，互不混流', () => {
    const s = useConversationStore.getState()
    s.appendLiveDelta('内部推演', 'executor', 'thinking')
    s.appendLiveDelta('正文陈述', 'executor', 'text')
    s.appendLiveDelta('（缺省归 text）', 'executor')
    expect(useConversationStore.getState().liveStreams).toEqual({
      executor: { thinking: '内部推演', text: '正文陈述（缺省归 text）' },
    })
  })

  // ── thinking 占位 ──

  it('thinking 占位：置位后由首个增量帧清除（任意通道）', () => {
    const s = useConversationStore.getState()
    s.beginAwaitingReply()
    expect(useConversationStore.getState().awaitingReply).toBe(true)
    s.appendLiveDelta('首字', undefined)
    expect(useConversationStore.getState().awaitingReply).toBe(false)
    s.beginAwaitingReply()
    s.appendLiveDelta('思考首字', 'planner', 'thinking')
    expect(useConversationStore.getState().awaitingReply).toBe(false)
  })

  it('thinking 占位：assistant 消息落地清除（回答终稿先于首增量的降级场景）', () => {
    const s = useConversationStore.getState()
    s.beginAwaitingReply()
    s.ingest({ ...msg(2), role: 'assistant', kind: 'message', content: '回答全文' })
    expect(useConversationStore.getState().awaitingReply).toBe(false)
  })

  it('thinking 占位：用户消息 ingest（补拉）不清除', () => {
    const s = useConversationStore.getState()
    s.beginAwaitingReply()
    s.ingest({ ...msg(1), role: 'user', kind: 'message', content: '我自己的消息' })
    expect(useConversationStore.getState().awaitingReply).toBe(true)
  })

  it('thinking 占位：reset 保留（新会话发送链路 open→reset 紧随置位，清掉会闪没）', () => {
    const s = useConversationStore.getState()
    s.beginAwaitingReply()
    s.reset()
    expect(useConversationStore.getState().awaitingReply).toBe(true)
  })

  it('thinking 占位：切旧会话由历史 ingest 清除（assistant 消息落地）', () => {
    const s = useConversationStore.getState()
    s.beginAwaitingReply()
    s.reset()
    // 切到旧会话：拉回的历史含 assistant 回答
    s.ingest({ ...msg(1), role: 'assistant', kind: 'message', content: '旧回答' })
    expect(useConversationStore.getState().awaitingReply).toBe(false)
  })

  // ── 任务生命周期终态节点清全部道 ──

  it('task_status 终态节点清全部活动道（停止后气泡不残留）', () => {
    const s = useConversationStore.getState()
    s.appendLiveDelta('规划中', 'planner')
    s.appendLiveDelta('执行中', 'executor')
    s.appendLiveDelta('回答', undefined)
    s.ingest({
      ...msg(3), role: 'assistant', kind: 'event',
      metadata: { kind: 'task_status', status: 'aborted' } as TimelineEventMeta,
    })
    const state = useConversationStore.getState()
    expect(state.liveStreams).toEqual({})
    expect(state.liveOrder).toEqual([])
  })

  it('task_status 非终态节点（dispatched）不清道', () => {
    const s = useConversationStore.getState()
    s.appendLiveDelta('规划中', 'planner')
    s.ingest({
      ...msg(3), role: 'assistant', kind: 'event',
      metadata: { kind: 'task_status', status: 'dispatched' } as TimelineEventMeta,
    })
    expect(useConversationStore.getState().liveStreams).toEqual({ planner: { thinking: '', text: '规划中' } })
  })
})


it('撤回通知与讨论原文乱序，回放也不能恢复已撤回的正文', () => {
  const store = useConversationStore.getState()
  const original = { seq:1,role:'user',kind:'event',conversation_id:'c',content:'讨论原文',created_at:'',metadata:{kind:'discussion'} } as import('@/api/types').Message
  const notice = { ...original, seq:2, content:'', metadata:{kind:'withdrawal',target_seq:1} } as import('@/api/types').Message
  for (const batch of [[notice,original], [original,notice]]) {
    store.reset()
    for (const m of [...batch,original]) store.ingest(m)
    const { messages, lastSeq } = useConversationStore.getState()
    expect(messages).toHaveLength(1)
    expect(messages[0].content).toBe('')
    expect(messages[0].metadata?.withdrawn).toBe(true)
    expect(lastSeq).toBe(2)
  }
})


it('同一成员不同轮次的流式正文独立，终稿只清掉自己的气泡', () => {
  const store = useConversationStore.getState()
  store.reset()
  store.appendLiveDelta('第一份', 'member', 'text', 'one')
  store.appendLiveDelta('第二份', 'member', 'text', 'two')
  const final = reasoningFinal(1, 'member')
  final.metadata!.round_id = 'two'
  store.ingest(final)
  expect(useConversationStore.getState().liveStreams).toEqual({ 'member:one': { thinking: '', text: '第一份' } })
})


it('先收到撤回回执再收到撤回通知，序号推进，嵌套回复保留关联但不保留提及', () => {
  const store = useConversationStore.getState()
  store.reset()
  const meta = { kind: 'discussion', actor: 'reader', reply_to: 1, mentions: ['assistant'] } as TimelineEventMeta
  const m: Message = { ...msg(2), role: 'user', content: '原文', metadata: meta }
  store.ingest(m)
  store.ingest({ ...m, content: '', metadata: { ...meta, withdrawn: true } })
  store.ingest({ ...msg(4), metadata: { kind: 'withdrawal', target_seq: 2 } as TimelineEventMeta })
  store.ingest(m)
  const state = useConversationStore.getState()
  expect(state.lastSeq).toBe(4)
  expect(state.seqSet.has(4)).toBe(true)
  expect(state.messages).toHaveLength(1)
  expect(state.messages[0]).toMatchObject({ content: '', metadata: { withdrawn: true, mentions: [], reply_to: 1 } })
})


it('长历史按会话一次加载并去重，撤回正文在首次渲染前即清除', () => {
  const store = useConversationStore.getState()
  store.reset()
  const batch = Array.from({ length: 5000 }, (_, i) => msg(i + 1))
  batch[0] = { ...msg(1), role: 'user', content: '不可回显', metadata: { kind: 'discussion' } as TimelineEventMeta }
  const updates: number[] = []
  const stop = useConversationStore.subscribe(state => updates.push(state.messages.length))
  try {
    store.ingestHistory('c1', [
      ...batch.reverse(), msg(33), { ...msg(6000), conversation_id: 'c2' },
      { ...msg(5001), metadata: { kind: 'withdrawal', target_seq: 1 } as TimelineEventMeta },
    ])
  } finally { stop() }
  const state = useConversationStore.getState()
  expect(updates).toEqual([5000])
  expect(state.messages[0]).toMatchObject({ seq: 1, content: '', metadata: { withdrawn: true } })
  expect(state.lastSeq).toBe(5001)
  expect(state.seqSet.size).toBe(5001)
})

it('公告不会冒充助手的回答', () => {
  const store = useConversationStore.getState()
  store.reset()
  store.beginAwaitingReply()
  store.ingest({ ...msg(1), metadata: { kind: 'announcement' } as TimelineEventMeta })
  expect(useConversationStore.getState().awaitingReply).toBe(true)
  store.disconnect()
})

// 系统的提示是对这条消息的交代（没能回答、没能写入）：它到了，「正在思考」的占位就该退场——不会有回答来了。
// 它不是任何成员的发言，谁的流式气泡都不清。
it('系统的提示到了，等待回应的占位退场', () => {
  const store = useConversationStore.getState()
  store.reset()
  store.beginAwaitingReply()
  store.appendLiveDelta('规划', 'planner', 'text', 'r1')
  store.ingest({ ...msg(1), metadata: { kind: 'notice' } as TimelineEventMeta })
  expect(useConversationStore.getState().awaitingReply).toBe(false)
  expect(useConversationStore.getState().liveOrder).toEqual(['planner:r1'])
})


it('新建会话时等待提示只跟随原会话，切到空白会话也不会串群', () => {
  const store = useConversationStore.getState()
  store.beginAwaitingReply('first')
  store.reset('first')
  expect(useConversationStore.getState().awaitingReply).toBe(true)
  store.reset('second')
  expect(useConversationStore.getState().awaitingReply).toBe(false)
})

describe('求答的处境更新同一条消息', () => {
  beforeEach(() => useConversationStore.getState().reset())

  const ask = (state: string, outcome?: string): Message => ({
    ...msg(7),
    content: '换不换入口？',
    metadata: { kind: 'discussion', agent_name: 'executor', ask: outcome ? { state, outcome } : { state } } as TimelineEventMeta,
  })

  it('等待回应 → 已回应：后到的版本替换原消息，不多出一条', () => {
    const s = useConversationStore.getState()
    s.ingest(ask('waiting'))
    s.ingest(ask('closed', 'answered'))
    const state = useConversationStore.getState()
    expect(state.messages).toHaveLength(1)
    expect(state.messages[0].metadata?.ask).toEqual({ state: 'closed', outcome: 'answered' })
    expect(state.lastSeq).toBe(7)
  })

  it('不是求答的消息重复到达照旧忽略', () => {
    const s = useConversationStore.getState()
    s.ingest(msg(1))
    s.ingest({ ...msg(1), content: '改过的正文' })
    expect(useConversationStore.getState().messages[0].content).toBe('')
  })

  it('自动识别的结论到了：同一条消息换成带结论的版本，不多出一条', () => {
    const s = useConversationStore.getState()
    const user = (intent?: 'ask'): Message =>
      ({ ...msg(3), role: 'user', content: '现在进度如何', metadata: intent ? { actor: 'admin', intent } : { actor: 'admin' } } as unknown as Message)
    s.ingest(user())
    s.ingest(user('ask'))
    const state = useConversationStore.getState()
    expect(state.messages).toHaveLength(1)
    expect(state.messages[0].metadata?.intent).toBe('ask')
  })
})
