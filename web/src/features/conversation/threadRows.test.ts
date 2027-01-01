import { describe, expect, it } from 'vitest'
import { agentActivity, authorOf, buildThreadRows, filterThreadRows, groupSteps, pairToolResults, isSkeleton, roundKey, type ThreadView } from './threadRows'
import type { Message } from '@/api/types'

const base = { conversation_id: 'c', created_at: '', content: '' }

function toolMsg(seq: number, kind: 'tool_call' | 'tool_result', agent: string, tool: string): Message {
  return {
    seq: seq,
    role: 'assistant',
    kind: 'event',
    ...base,
    metadata: { kind, agent_name: agent, tool_name: tool },
  } as Message
}

describe('调用配对与未返回的调用', () => {
  it('配对完成的调用不在执行中集合', () => {
    const msgs = [
      toolMsg(1, 'tool_call', 'executor', 'command_run'),
      toolMsg(2, 'tool_result', 'executor', 'command_run'),
    ]
    expect(pairToolResults(msgs).running.size).toBe(0)
  })

  it('悬挂 call（已发未见配对 result）在执行中集合', () => {
    const msgs = [
      toolMsg(1, 'tool_call', 'executor', 'command_run'),
      toolMsg(2, 'tool_result', 'executor', 'command_run'),
      toolMsg(3, 'tool_call', 'executor', 'command_run'),
    ]
    const running = pairToolResults(msgs).running
    expect(running.size).toBe(1)
    expect(running.has(3)).toBe(true)
  })

  it('并发同名工具交错到达按 FIFO 配对（call call result → 首个消耗，末个执行中）', () => {
    const msgs = [
      toolMsg(1, 'tool_call', 'executor', 'command_run'),
      toolMsg(2, 'tool_call', 'executor', 'command_run'),
      toolMsg(3, 'tool_result', 'executor', 'command_run'),
    ]
    const running = pairToolResults(msgs).running
    expect(running.size).toBe(1)
    expect(running.has(2)).toBe(true)
  })

  it('不同 agent / 工具互不串配', () => {
    const msgs = [
      toolMsg(1, 'tool_call', 'executor', 'command_run'),
      toolMsg(2, 'tool_result', 'evaluator', 'command_run'), // 异 agent result 不消耗
      toolMsg(3, 'tool_result', 'executor', 'http_request'), // 异工具 result 不消耗
    ]
    const running = pairToolResults(msgs).running
    expect(running.size).toBe(1)
    expect(running.has(1)).toBe(true)
  })
})

// call_id 关联配对：并发同名工具乱序完成（call1 call2 result2 result1）时
// FIFO 会把 result2 配给 call1——事件内联身份后按 ID 精确配对。
describe('call_id 配对', () => {
  function toolMsgWithId(
    seq: number,
    kind: 'tool_call' | 'tool_result',
    agent: string,
    tool: string,
    callId?: string,
  ): Message {
    const m = toolMsg(seq, kind, agent, tool)
    if (callId) m.metadata!.call_id = callId
    return m
  }

  it('乱序完成按 call_id 精确配对（FIFO 会错配的场景）', () => {
    const msgs = [
      toolMsgWithId(1, 'tool_call', 'executor', 'http_request', 'c1'),
      toolMsgWithId(2, 'tool_call', 'executor', 'http_request', 'c2'),
      toolMsgWithId(3, 'tool_result', 'executor', 'http_request', 'c2'), // B 先完成
      toolMsgWithId(4, 'tool_result', 'executor', 'http_request', 'c1'),
    ]
    const pairs = pairToolResults(msgs)
    expect(pairs.matched.get(2)?.seq).toBe(3) // c2 的 result（seq3）配给 call2——FIFO 会错配给 call1
    expect(pairs.matched.get(1)?.seq).toBe(4) // c1 的 result（seq4）配给 call1
    expect(pairs.orphanResults.length).toBe(0)
  })

  it('同一成员在两轮中使用相同调用编号时，迟到的结果不串轮', () => {
    const msgs = ['first', 'second', 'first', 'second'].map((round, i) => {
      const msg = toolMsgWithId(i + 1, i < 2 ? 'tool_call' : 'tool_result', 'member', 'read', 'c1')
      msg.metadata!.round_id = round
      return msg
    })
    const { matched } = pairToolResults(msgs)
    expect(matched.get(1)?.seq).toBe(3)
    expect(matched.get(2)?.seq).toBe(4)
  })

  it('带 call_id 但 call 事件丢失的 result 是孤儿（不 FIFO 错拿他人 call）', () => {
    const msgs = [
      toolMsg(1, 'tool_call', 'executor', 'http_request'), // 历史无 call_id
      toolMsgWithId(2, 'tool_result', 'executor', 'http_request', 'lost'),
    ]
    const pairs = pairToolResults(msgs)
    expect(pairs.orphanResults.length).toBe(1)
    expect(pairs.matched.size).toBe(0)
    expect(pairToolResults(msgs).running.size).toBe(1) // 旧 call 仍未完成
  })

  it('无 call_id 的历史事件仍按 FIFO 配对', () => {
    const msgs = [
      toolMsg(1, 'tool_call', 'executor', 'http_request'),
      toolMsg(2, 'tool_call', 'executor', 'http_request'),
      toolMsg(3, 'tool_result', 'executor', 'http_request'),
    ]
    const pairs = pairToolResults(msgs)
    expect(pairs.matched.get(1)?.seq).toBe(3)
    expect(pairToolResults(msgs).running.has(2)).toBe(true)
  })
})

describe('buildThreadRows：工具事件归到所属的轮', () => {
  const deps = { dayKey: () => '', dayLabel: () => '' }

  function toolMsgInRound(seq: number, kind: 'tool_call' | 'tool_result', agent: string, roundId: string): Message {
    const m = toolMsg(seq, kind, agent, 'command_run')
    m.metadata!.round_id = roundId
    return m
  }
  function reasoningInRound(seq: number, agent: string, roundId: string): Message {
    const m = { ...base, seq, role: 'assistant', kind: 'event', content: '结论', metadata: { kind: 'reasoning', agent_name: agent, round_id: roundId } }
    return m as Message
  }

  // 执行者并行跑两个动作：同一 agent 的工具事件交错到达，先结束的轮只领走自己那一轮的
  it('带轮次标识：并行的两轮各领各的工具事件', () => {
    const rows = buildThreadRows(
      [
        toolMsgInRound(1, 'tool_call', 'executor', 'a'),
        toolMsgInRound(2, 'tool_call', 'executor', 'b'),
        toolMsgInRound(3, 'tool_result', 'executor', 'a'),
        toolMsgInRound(4, 'tool_call', 'executor', 'b'),
        reasoningInRound(5, 'executor', 'a'),
        toolMsgInRound(6, 'tool_result', 'executor', 'b'),
        reasoningInRound(7, 'executor', 'b'),
      ],
      deps,
    )
    expect(rows.map((r) => r.kind)).toEqual(['msg', 'msg'])
    expect(toolsOf(rows[0]).map((t) => t.seq)).toEqual([1, 3])
    expect(toolsOf(rows[1]).map((t) => t.seq)).toEqual([2, 4, 6])
  })

  it('终稿之后才补到的同轮结果只归原轮，续接后不会产生新的在途轮', () => {
    const rows = buildThreadRows([
      toolMsgInRound(1, 'tool_call', 'executor', 'old'),
      reasoningInRound(2, 'executor', 'old'),
      { ...base, seq: 3, role: 'assistant', kind: 'event', metadata: { kind: 'task_status', status: 'completed' } } as Message,
      toolMsgInRound(4, 'tool_result', 'executor', 'old'),
      toolMsgInRound(5, 'tool_call', 'executor', 'new'),
    ], deps, true)
    expect(rows.map(r => r.kind)).toEqual(['msg', 'msg', 'round'])
    expect(toolsOf(rows[0]).map(t => t.seq)).toEqual([1, 4])
    expect(toolsOf(rows[2]).map(t => t.seq)).toEqual([5])
  })

  it('不带标识的事件归同一 agent 的下一条终稿', () => {
    const rows = buildThreadRows(
      [
        toolMsg(1, 'tool_call', 'planner', 'corpus_search'),
        toolMsg(2, 'tool_call', 'executor', 'http_request'), // 另一个 agent 的，不归规划者
        reasoningInRound(3, 'planner', 'p'),
      ],
      deps,
    )
    expect(toolsOf(rows[0]).map((t) => t.seq)).toEqual([1])
    expect(rows[1]).toMatchObject({ kind: 'round', agent: 'executor', process: [expect.objectContaining({ seq: 2 })] })
  })

  it('终稿没到的轮排在线程最后，按首个事件的出现顺序', () => {
    const rows = buildThreadRows(
      [
        toolMsgInRound(1, 'tool_call', 'evaluator', 'v'),
        toolMsgInRound(2, 'tool_call', 'executor', 'e'),
        reasoningInRound(3, 'planner', 'p'),
      ],
      deps,
    )
    // 终稿行在前；两个没有终稿的轮按各自首个事件（seq 1、seq 2）的先后排在后面
    expect(rows[0]).toMatchObject({ kind: 'msg', msg: { seq: 3 } })
    expect(rows.slice(1).map((r) => (r.kind === 'round' ? r.agent : r.kind))).toEqual(['evaluator', 'executor'])
  })

  it('一轮从在途变成已出终稿，折叠组的标识不变（展开状态跟着它走）', () => {
    const inFlight = buildThreadRows([toolMsgInRound(1, 'tool_call', 'executor', 'a')], deps)
    const concluded = buildThreadRows([toolMsgInRound(1, 'tool_call', 'executor', 'a'), reasoningInRound(2, 'executor', 'a')], deps)
    expect(roundKey(toolsOf(inFlight[0]))).toBe(roundKey(toolsOf(concluded[0])))
  })
})

describe('按智能体筛选', () => {
  const deps = { dayKey: (iso: string) => iso, dayLabel: (iso: string) => iso }
  const at = (m: Message, day: string) => ({ ...m, created_at: day })
  const assistantMsg = (seq: number): Message =>
    ({ ...base, seq, role: 'assistant', kind: 'message', content: '回答', metadata: null }) as Message

  // 三天：第一天有人的指令、两个智能体各一轮与任务状态；第二天只有助手的回答；第三天只有人的指令
  function sample(): ThreadRowLike[] {
    return buildThreadRows(
      [
        at(userMsgLike(1, '第一条指令'), 'd1'),
        { ...base, seq: 2, role: 'assistant', kind: 'event', content: '规划', metadata: { kind: 'reasoning', agent_name: 'planner' }, created_at: 'd1' } as Message,
        { ...base, seq: 3, role: 'assistant', kind: 'event', content: '执行', metadata: { kind: 'reasoning', agent_name: 'executor' }, created_at: 'd1' } as Message,
        { ...base, seq: 4, role: 'assistant', kind: 'event', content: '', metadata: { kind: 'task_status', status: 'completed' }, created_at: 'd1' } as Message,
        at(assistantMsg(5), 'd2'),
        at(userMsgLike(6, '第三条指令'), 'd3'),
      ],
      deps,
    ) as ThreadRowLike[]
  }
  const outline = (rows: ThreadRowLike[]) =>
    rows.map((r) => (r.kind === 'divider' ? `divider:${r.label}` : r.kind === 'msg' ? `msg:${r.msg.metadata?.kind ?? r.msg.role}` : r.kind))

  it('只留选中的那几个智能体的行；人的指令与系统节点留着做上下文', () => {
    expect(outline(filterThreadRows(sample(), ['executor']))).toEqual([
      'divider:d1',
      'msg:user',
      'msg:reasoning',
      'msg:task_status',
      'divider:d3',
      'msg:user',
    ])
    expect(outline(filterThreadRows(sample(), ['assistant']))).toEqual([
      'divider:d1',
      'msg:user',
      'msg:task_status',
      'divider:d2',
      'msg:assistant',
      'divider:d3',
      'msg:user',
    ])
  })

  it('多选：选中的都留着，没选的隐去', () => {
    expect(outline(filterThreadRows(sample(), ['executor', 'assistant']))).toEqual([
      'divider:d1',
      'msg:user',
      'msg:reasoning',
      'msg:task_status',
      'divider:d2',
      'msg:assistant',
      'divider:d3',
      'msg:user',
    ])
  })

  it('一个都没选时原样返回', () => {
    const rows = sample()
    expect(filterThreadRows(rows, [])).toBe(rows)
  })

  it('等人决定的审批是骨架：只看某个智能体时也留着，免得漏看要处理的事', () => {
    const rows = buildThreadRows(
      [
        { ...base, seq: 1, role: 'assistant', kind: 'event', content: '规划', metadata: { kind: 'reasoning', agent_name: 'planner' }, created_at: 'd1' } as Message,
        { ...base, seq: 2, role: 'assistant', kind: 'event', content: '', metadata: { kind: 'approval', approval_id: 'ap-1', agent_name: 'executor' }, created_at: 'd1' } as Message,
      ],
      deps,
    ) as ThreadRowLike[]
    expect(outline(filterThreadRows(rows, ['planner']))).toEqual(['divider:d1', 'msg:reasoning', 'msg:approval'])
  })

  // 系统的提示是程序的交代（回答没能生成、要求没能写进任务、成员没能回应）：不属于任何成员，按成员筛选时
  // 留着；切到哪个视图也留着——它说的正是那件事没办成。
  it('系统的提示是骨架：按成员筛选时留着，哪个视图里都留着', () => {
    const rows = buildThreadRows(
      [
        { ...base, seq: 1, role: 'assistant', kind: 'event', content: '规划', metadata: { kind: 'reasoning', agent_name: 'planner' }, created_at: 'd1' } as Message,
        { ...base, seq: 2, role: 'assistant', kind: 'event', content: '（回答生成失败，请重试）', metadata: { kind: 'notice' }, created_at: 'd1' } as Message,
      ],
      deps,
    ) as ThreadRowLike[]
    expect(outline(filterThreadRows(rows, ['planner']))).toEqual(['divider:d1', 'msg:reasoning', 'msg:notice'])
    expect(outline(filterThreadRows(rows, [], 'discussion'))).toEqual(['divider:d1', 'msg:notice'])
    expect(outline(filterThreadRows(rows, [], 'results'))).toEqual(['divider:d1', 'msg:notice'])
    expect(outline(filterThreadRows(rows, [], 'work'))).toEqual(['divider:d1', 'msg:reasoning', 'msg:notice'])
  })

  it('智能体清单：登记过的身份在前，其余按首现；条目数一轮算一条，工具调用数是它各轮的和', () => {
    const rows = buildThreadRows(
      [
        { ...base, seq: 1, role: 'assistant', kind: 'event', content: '', metadata: { kind: 'reasoning', agent_name: 'custom-agent' } } as Message,
        { ...base, seq: 2, role: 'assistant', kind: 'event', content: '', metadata: { kind: 'reasoning', agent_name: 'evaluator' } } as Message,
        { ...base, seq: 3, role: 'assistant', kind: 'event', content: '', metadata: { kind: 'reasoning', agent_name: 'planner' } } as Message,
        toolMsg(4, 'tool_call', 'evaluator', 'http_request'), // 没有终稿的轮也算一条
        at(assistantMsg(5), ''),
      ],
      deps,
    )
    expect(agentActivity(rows)).toEqual([
      { name: 'planner', count: 1, toolCalls: 0 },
      { name: 'evaluator', count: 2, toolCalls: 1 },
      { name: 'assistant', count: 1, toolCalls: 0 },
      { name: 'custom-agent', count: 1, toolCalls: 0 },
    ])
  })

  it('工具调用数：已出终稿的轮与还没有终稿的轮都算，结果事件不算', () => {
    const rows = buildThreadRows(
      [
        toolMsg(1, 'tool_call', 'executor', 'http_request'),
        toolMsg(2, 'tool_result', 'executor', 'http_request'),
        toolMsg(3, 'tool_call', 'executor', 'command_run'),
        { ...base, seq: 4, role: 'assistant', kind: 'event', content: '', metadata: { kind: 'reasoning', agent_name: 'executor' } } as Message,
        toolMsg(5, 'tool_call', 'executor', 'graph_read'),
      ],
      deps,
    )
    expect(agentActivity(rows)).toEqual([{ name: 'executor', count: 2, toolCalls: 3 }])
  })
})

type ThreadRowLike = ReturnType<typeof buildThreadRows>[number]
/** 一行名下的工具过程事件（msg 行的 tools，或 round 行的 tools）。 */
function toolsOf(row: ThreadRowLike): Message[] {
  if (row.kind === 'divider') return []
  return row.kind === 'round' ? row.process : (row.process ?? [])
}
function userMsgLike(seq: number, content: string): Message {
  return { ...base, seq, role: 'user', kind: 'message', metadata: null, content } as Message
}

describe('groupSteps', () => {
  const inStep = (m: Message, step?: string): Message =>
    ({ ...m, metadata: { ...m.metadata!, round_id: 'r', ...(step ? { step_id: step } : {}) } }) as Message
  const stepMsg = (seq: number, step: string): Message =>
    ({
      seq,
      role: 'assistant',
      kind: 'event',
      ...base,
      content: '想一步',
      metadata: { kind: 'step', agent_name: 'executor', round_id: 'r', step_id: step },
    }) as Message

  // 一步的思考与它调起的工具归一组，组按首个事件的先后；没写思考的一步只有工具
  it('按步分组：思考与它的工具同组，组按先后', () => {
    const process = [
      stepMsg(1, 'a'),
      inStep(toolMsg(2, 'tool_call', 'executor', 'http_request'), 'a'),
      inStep(toolMsg(3, 'tool_result', 'executor', 'http_request'), 'a'),
      inStep(toolMsg(4, 'tool_call', 'executor', 'command_run'), 'b'),
    ]
    const groups = groupSteps(process)
    expect(groups.map((g) => g.key)).toEqual(['step-a', 'step-b'])
    expect(groups[0].thought?.seq).toBe(1)
    expect(groups[0].tools.map((t) => t.seq)).toEqual([2, 3])
    expect(groups[1].thought).toBeUndefined()
    expect(groups[1].tools.map((t) => t.seq)).toEqual([4])
  })

  // 标识上线之前的轮没有步：全部工具一组，组的标识沿用轮的标识（展开状态不丢）
  it('没有步标识的过程事件共用一组', () => {
    const process = [inStep(toolMsg(1, 'tool_call', 'executor', 'command_run')), inStep(toolMsg(2, 'tool_result', 'executor', 'command_run'))]
    const groups = groupSteps(process)
    expect(groups).toHaveLength(1)
    expect(groups[0].key).toBe(roundKey(process))
    expect(groups[0].tools).toHaveLength(2)
  })

  // 步记录是一轮的过程，归进它那一轮，不单独成行
  it('步记录归进它那一轮，不单独成行', () => {
    const final = {
      seq: 3,
      role: 'assistant',
      kind: 'event',
      ...base,
      content: '完成',
      metadata: { kind: 'reasoning', agent_name: 'executor', round_id: 'r' },
    } as Message
    const rows = buildThreadRows([stepMsg(1, 'a'), inStep(toolMsg(2, 'tool_call', 'executor', 'command_run'), 'a'), final], {
      dayKey: () => '',
      dayLabel: () => '',
    })
    expect(rows).toHaveLength(1)
    expect(rows[0]).toMatchObject({ kind: 'msg', process: [expect.objectContaining({ seq: 1 }), expect.objectContaining({ seq: 2 })] })
  })
})

describe('工作轮的历史边界', () => {
  const deps = { dayKey: (day: string) => day, dayLabel: (day: string) => day }
  const status = (seq: number, status: string) => ({ ...base, seq, role: 'assistant', kind: 'event', metadata: { kind: 'task_status', status } } as Message)

  it.each(['completed', 'aborted', 'failed', 'paused'])('%s 前未结束的旧轮按原日期归位，不能被续接后的同一成员领走', (state) => {
    const messages = [
      { ...toolMsg(1, 'tool_call', 'executor', 'x'), created_at: 'd1' },
      { ...status(2, state), created_at: 'd2' }, status(3, 'resumed'),
      { ...base, seq: 4, role: 'assistant', kind: 'event', metadata: { kind: 'reasoning', agent_name: 'executor' } } as Message,
      toolMsg(5, 'tool_call', 'executor', 'x'),
    ]
    const rows = buildThreadRows(messages, deps)
    expect(rows.map((r) => r.kind === 'divider' ? r.label : r.kind)).toEqual(['d1', 'history', 'd2', 'msg', 'msg', 'msg', 'round'])
    expect(toolsOf(rows[4])).toEqual([])
    expect(toolsOf(rows[5])).toEqual([])
    expect(pairToolResults(messages).running).toEqual(new Set([5]))
    expect(buildThreadRows(messages, deps, false).at(-1)?.kind).toBe('history')
  })

  it('结果与结局只留正式结果、终态与提示；任务中间状态仍在工作里', () => {
    const rows = buildThreadRows([
      ...['dispatched', 'started', 'paused', 'resumed', 'completed', 'aborted', 'failed'].map((value, i) => status(i + 1, value)),
      ...['reasoning', 'finding', 'approval', 'steering', 'notice'].map((kind, i) => ({
        ...base, seq: 8 + i, role: 'assistant', kind: 'event', metadata: { kind, agent_name: 'evaluator', output_check: 'passed' },
      } as Message)),
      toolMsg(13, 'tool_call', 'planner', 'x'),
    ], deps)
    expect(filterThreadRows(rows, [], 'results').map((r) => r.key)).toEqual([5, 6, 7, 9, 12])
    expect(filterThreadRows(rows, ['planner'], 'results').map((r) => r.key)).toEqual([5, 6, 7, 12])
    expect(filterThreadRows(rows, [], 'work').map((r) => r.key)).toEqual([1, 2, 3, 4, 5, 6, 7, 8, 10, 11, 12, 'round-13'])
  })
})


it('只读问答不重置工作记录的轮号，新的正式指令才重置', () => {
  const report = (seq: number) => ({ ...base, seq, role: 'assistant', kind: 'event',
    metadata: { kind: 'reasoning', agent_name: 'member' } } as Message)
  const question = { ...userMsgLike(2, '解释一下'), metadata: { mentions: ['assistant'] } } as Message
  const rows = buildThreadRows([report(1), question, report(3), userMsgLike(4, '下一项'), report(5)], {
    dayKey: () => '', dayLabel: () => '',
  })
  expect(rows.flatMap((row) => row.kind === 'msg' && row.round ? [row.round] : [])).toEqual([1, 2, 1])
})

describe('工作群里的点名、回应与发言', () => {
  const user = (seq: number, content: string, mentions?: string[]): Message =>
    ({ seq, role: 'user', kind: 'message', ...base, content, metadata: mentions ? { mentions } : null }) as Message
  const speech = (seq: number, agent: string, content: string, extra: Record<string, unknown> = {}): Message =>
    ({ seq, role: 'assistant', kind: 'event', ...base, content, metadata: { kind: 'discussion', agent_name: agent, ...extra } }) as Message
  const reasoning = (seq: number, agent: string, extra: Record<string, unknown> = {}): Message =>
    ({ seq, role: 'assistant', kind: 'event', ...base, metadata: { kind: 'reasoning', agent_name: agent, ...extra } }) as Message

  it('成员的发言归发言的成员，不是骨架；人的讨论仍是骨架', () => {
    const rows = buildThreadRows([user(1, '开始', []), speech(2, 'executor', '登录页有验证码'), user(3, '看到了')],
      { dayKey: () => '', dayLabel: () => '' })
    expect(rows.map((r) => r.kind === 'msg' ? r.msg.seq : r.key)).toEqual([1, 2, 3])
    expect(authorOf((rows[1] as { msg: Message }).msg)).toBe('executor')
    expect(isSkeleton(rows[1])).toBe(false)
    expect(isSkeleton(rows[2])).toBe(true)
    expect(agentActivity(rows).map((a) => [a.name, a.count])).toEqual([['executor', 1]])
  })

  it('回应轮不占轮号：轮号数的是任务自指令以来的工作，回应是群里的答问', () => {
    const rows = buildThreadRows([
      user(1, '@规划者 为什么先测登录页', ['planner']),
      reasoning(2, 'planner', { reply_to: 1, text: '按目标，登录页是第一项' }),
      reasoning(3, 'executor', { text: '已认领动作' }),
      user(4, '@执行者 那条请求为什么重放', ['executor']),
      reasoning(5, 'executor', { reply_to: 4, text: '重放了两次' }),
    ], { dayKey: () => '', dayLabel: () => '' })
    const rounds = rows.filter((r) => r.kind === 'msg').map((r) => (r as { round?: number }).round)
    expect(rounds).toEqual([undefined, undefined, 1, undefined, undefined])
  })

  it('讨论视图有公开讨论、成员发言、回应轮与助手的回答；工作与结果视图里没有回应轮', () => {
    const assistantReply = { seq: 9, role: 'assistant', kind: 'message', ...base, content: '还没有', metadata: { reply_to: 1 } } as Message
    const rows = buildThreadRows([
      user(1, '那个动作开始了吗'),
      speech(2, 'executor', '已认领'),
      reasoning(3, 'planner', { reply_to: 1, text: '还没开始' }),
      reasoning(4, 'executor', { text: '做完了' }),
      assistantReply,
    ], { dayKey: () => '', dayLabel: () => '' })
    const seqs = (view: ThreadView) => filterThreadRows(rows, [], view).filter((r) => r.kind === 'msg').map((r) => (r as { msg: Message }).msg.seq)
    expect(seqs('discussion')).toEqual([1, 2, 3, 9])
    expect(seqs('work')).toEqual([4])
    expect(seqs('results')).toEqual([])
    expect(seqs('all')).toEqual([1, 2, 3, 4, 9])
  })

  it('问助手的消息不打断轮次，点到工作成员的也一样；自动识别下的指令打断', () => {
    const roundsOf = (msgs: Message[]) => buildThreadRows(msgs, { dayKey: () => '', dayLabel: () => '' })
      .filter((r) => r.kind === 'msg').map((r) => (r as { round?: number }).round)
    expect(roundsOf([
      user(1, '开始测', []),
      reasoning(2, 'planner', { text: '规划好了' }),
      { seq: 3, role: 'user', kind: 'message', ...base, content: '@规划者 为什么', metadata: { ask_only: true, mentions: ['planner'] } } as Message,
      reasoning(4, 'planner', { text: '第二份工作' }),
    ])).toEqual([undefined, 1, undefined, 2])
    expect(roundsOf([
      user(1, '开始测', []),
      reasoning(2, 'planner', { text: '规划好了' }),
      user(3, '@规划者 再看一下找回密码页', ['planner']),
      reasoning(4, 'planner', { text: '重新规划' }),
    ])).toEqual([undefined, 1, undefined, 1])
  })

  it('自动识别的消息照判出来的结论算：提问与没判出来的都不打断轮次，指令才打断', () => {
    const roundsOf = (msgs: Message[]) => buildThreadRows(msgs, { dayKey: () => '', dayLabel: () => '' })
      .filter((r) => r.kind === 'msg').map((r) => (r as { round?: number }).round)
    const auto = (seq: number, content: string, intent: 'ask' | 'action' | 'undetermined'): Message =>
      ({ seq, role: 'user', kind: 'message', ...base, content, metadata: { mentions: ['planner'], intent } } as Message)
    expect(roundsOf([
      user(1, '开始测', []),
      reasoning(2, 'planner', { text: '规划好了' }),
      auto(3, '为什么先测首页', 'ask'),
      auto(4, '那个弄一下', 'undetermined'),
      reasoning(5, 'planner', { text: '第二份工作' }),
      auto(6, '再看一下找回密码页', 'action'),
      reasoning(7, 'planner', { text: '重新规划' }),
    ])).toEqual([undefined, 1, undefined, undefined, 2, undefined, 1])
  })

  it('按智能体筛选：成员的发言与它的回应归它，人的消息留作骨架', () => {
    const rows = buildThreadRows([
      user(1, '@规划者 为什么先测登录页', ['planner']),
      speech(2, 'executor', '登录页有验证码'),
      reasoning(3, 'planner', { reply_to: 1, text: '按目标' }),
    ], { dayKey: () => '', dayLabel: () => '' })
    const seqs = filterThreadRows(rows, ['planner']).filter((r) => r.kind === 'msg').map((r) => (r as { msg: Message }).msg.seq)
    expect(seqs).toEqual([1, 3])
  })
})
