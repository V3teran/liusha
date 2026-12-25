import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { useAuthStore } from '@/stores/auth'
import { WorkgroupContext } from '@/features/workgroup/useWorkgroup'
import * as conversations from '@/api/conversations'
import { toast } from '@/components/ui/toast'
import { TimelineThread } from './TimelineThread'
import { useConversationStore } from '@/stores/conversation'
import type { Message, TimelineEventMeta } from '@/api/types'

const base = { conversation_id: 'c', created_at: '', content: '' }

function userMsg(seq: number, content: string): Message {
  return { seq: seq, role: 'user', kind: 'message', metadata: null, ...base, content: content } as Message
}

function reasoningMsg(seq: number, agentName: string, text = '思考'): Message {
  return {
    seq: seq,
    role: 'assistant',
    kind: 'event',
    metadata: { kind: 'reasoning', text, agent_name: agentName, tool_name: '', args: '', result: '', duration_ms: 0, err: '', in_tokens: 0, out_tokens: 0, latency_ms: 0, thinking: '' },
    ...base,
  } as Message
}

function toolCallMsg(seq: number, agentName: string): Message {
  return {
    seq: seq,
    role: 'assistant',
    kind: 'event',
    metadata: { kind: 'tool_call', tool_name: 'command_run', args: 'ls', result: '', duration_ms: 0, err: '', agent_name: agentName, text: '', in_tokens: 0, out_tokens: 0, latency_ms: 0, thinking: '' },
    ...base,
  } as Message
}

function toolResultMsg(seq: number, agentName: string): Message {
  return {
    seq: seq,
    role: 'assistant',
    kind: 'event',
    metadata: { kind: 'tool_result', tool_name: 'command_run', args: '', result: 'ok', duration_ms: 12, err: '', agent_name: agentName, text: '', in_tokens: 0, out_tokens: 0, latency_ms: 0, thinking: '' },
    ...base,
  } as Message
}

const flush = () => new Promise<void>((r) => setTimeout(r, 0))
// 用例不关心筛选：不选任何智能体
const unfiltered = { agents: [] as string[], onAgentsChange: () => {} }

describe('TimelineThread', () => {
  beforeEach(() => useConversationStore.getState().reset())

  it('渲染 store 中的消息', () => {
    const s = useConversationStore.getState()
    s.ingest(userMsg(1, '扫这个目标'))
    render(<TimelineThread {...unfiltered} />)
    expect(screen.getByText('扫这个目标')).toBeTruthy()
  })

  it('reasoning 终态卡渲染每轮用量 chip（metadata 用量驱动，含 k/s 简写）', () => {
    const s = useConversationStore.getState()
    const msg = reasoningMsg(2, 'planner', '规划完成')
    msg.metadata = { ...msg.metadata!, in_tokens: 4348, out_tokens: 800, latency_ms: 58882 }
    s.ingest(userMsg(1, '扫这个目标'))
    s.ingest(msg)
    render(<TimelineThread {...unfiltered} />)
    expect(screen.getByText('↑ 4.3k')).toBeTruthy()
    expect(screen.getByText('↓ 800')).toBeTruthy()
    expect(screen.getByText('58.9s')).toBeTruthy()
  })

  it('只展示明确的输出检查与挂起，不能把通过检查的轮当成正式结果', async () => {
    const s = useConversationStore.getState()
    const round = (seq: number, extra: Partial<TimelineEventMeta>) => {
      const msg = reasoningMsg(seq, 'planner', `工作摘要 ${seq}`)
      s.ingest({ ...msg, metadata: { ...msg.metadata!, ...extra } })
    }
    round(1, {})
    round(2, { output_check: 'passed' })
    round(3, { output_check: 'failed' })
    round(4, { suspended: true })
    s.appendLiveDelta('流式工作', 'planner')
    render(<TimelineThread {...unfiltered} active />)
    expect(screen.getAllByText(/输出检查/)).toHaveLength(2)
    expect(screen.getByText('输出检查通过')).toBeTruthy()
    expect(screen.getByText('输出检查未通过')).toBeTruthy()
    expect(screen.getByText('已挂起')).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: '结果与结局' }))
    expect(screen.getByText('当前视图暂无消息')).toBeTruthy()
    expect(screen.queryByText(/工作摘要/)).toBeNull()
    expect(document.querySelector('[data-live-node]')).toBeNull()
  })

  it('工具明确挂起但还没有轮终稿时，不显示正在推理，也不把挂起当执行成功', async () => {
    const s = useConversationStore.getState()
    s.ingest(toolCallMsg(1, 'executor'))
    const result = toolResultMsg(2, 'executor')
    s.ingest({ ...result, metadata: { ...result.metadata!, suspended: true, result: '' } })
    render(<TimelineThread {...unfiltered} active />)
    expect(screen.getByText('已挂起')).toBeTruthy()
    expect(screen.queryByText('推理中')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: /1 次工具调用/ }))
    expect(screen.getByText('已挂起，未执行')).toBeTruthy()
    expect(screen.queryByLabelText('执行成功')).toBeNull()
  })

  it('任务活跃时悬挂调用显示执行中，暂停或状态未加载时不推断为中断', async () => {
    const s = useConversationStore.getState()
    s.ingest(userMsg(1, '扫这个目标'))
    s.ingest(toolCallMsg(2, 'executor'))
    s.ingest(toolResultMsg(3, 'executor'))
    s.ingest(toolCallMsg(4, 'executor')) // 悬挂：已发 call 未见 result

    const { rerender } = render(<TimelineThread {...unfiltered} active />)
    expect(screen.getByText('执行中…')).toBeTruthy()

    rerender(<TimelineThread {...unfiltered} />)
    expect(screen.queryByText('执行中…')).toBeNull()
    expect(screen.getByText('未见终稿')).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: /2 次工具调用/ }))
    expect(screen.getByText('未收到结果')).toBeTruthy()
    expect(screen.queryByLabelText('已中断')).toBeNull()
  })

  it('工具调用折叠成一组，放在它所属智能体的卡里（还没出终稿的轮也在卡里，卡带可读的身份）', () => {
    const s = useConversationStore.getState()
    s.ingest(userMsg(1, 'hi'))
    s.ingest(toolCallMsg(2, 'planner'))
    render(<TimelineThread {...unfiltered} />)
    expect(screen.getByText(/1 次工具调用/)).toBeTruthy()
    // 身份不只靠颜色与图标：还没出结论的卡同样有文字身份行，写明它走到哪了
    const log = screen.getByRole('log')
    expect(within(log).getByText('规划')).toBeTruthy()
    expect(within(log).getByText('未见终稿')).toBeTruthy()
  })

  // 四 agent 平级平铺：认知循环是平级协作（bus 广播、互相制衡），不存在主从调度——
  // 身份由配色/图标/领头名承担，任何 agent 的行都不缩进（缩进语言保留给未来真正的
  // orchestrator→subagent 派发场景）。
  it('助手回答的思考与正文在同一张 agent 卡内（与任务消息同构）', () => {
    const s = useConversationStore.getState()
    s.ingest(userMsg(1, '你好'))
    s.ingest({
      ...base,
      seq: 2,
      role: 'assistant',
      kind: 'message',
      content: '你好，我是安全测试助手',
      metadata: { thinking: '用户在打招呼，简单回应' },
    } as Message)
    render(<TimelineThread {...unfiltered} />)
    // 同一张卡：思考折叠与正文同处一个气泡容器，身份头随卡展示
    const card = screen.getByText('你好，我是安全测试助手').closest('[data-card="agent"]') as HTMLElement
    expect(card).toBeTruthy()
    expect(within(card).getByRole('button', { name: /内部思考/ })).toBeTruthy()
    expect(within(card).getByText('助手')).toBeTruthy()
  })

  it('四 agent 行全部平铺（无主从缩进）', () => {
    const s = useConversationStore.getState()
    s.ingest(userMsg(1, 'hi'))
    s.ingest(reasoningMsg(2, 'planner', '规划任务'))
    s.ingest(reasoningMsg(3, 'executor', '执行注入测试'))
    s.ingest(toolCallMsg(4, 'executor'))
    const { container } = render(<TimelineThread {...unfiltered} />)
    expect(container.querySelector('.pl-6')).toBeFalsy()
    expect(screen.getAllByText('执行').length).toBeGreaterThan(0) // RoundConclusion 内 agent 领头
    expect(screen.getByText(/1 次工具调用/)).toBeTruthy()
  })

  it('monitor 行同样平铺且带领头标签', () => {
    const s = useConversationStore.getState()
    s.ingest(userMsg(1, 'hi'))
    s.ingest(reasoningMsg(2, 'monitor', '巡查任务'))
    s.ingest(toolCallMsg(3, 'monitor'))
    const { container } = render(<TimelineThread {...unfiltered} />)
    expect(container.querySelector('.pl-6')).toBeFalsy()
    expect(screen.getAllByText('监察').length).toBeGreaterThan(0)
  })

  it('流式思考道：增量到达时展示带 agent 配色的活动节点', () => {
    const s = useConversationStore.getState()
    s.appendLiveDelta('分析中…', 'evaluator')
    const { container } = render(<TimelineThread {...unfiltered} />)
    const card = container.querySelector('[data-card="reasoning"]')
    expect(card).toBeTruthy()
    expect(screen.getAllByText('评估').length).toBeGreaterThan(0)
  })

  it('多条思考道并发渲染（四 agent 并发场景）', () => {
    const s = useConversationStore.getState()
    s.appendLiveDelta('规划…', 'planner')
    s.appendLiveDelta('执行…', 'executor')
    const { container } = render(<TimelineThread {...unfiltered} />)
    expect(container.querySelectorAll('[data-live-node]')).toHaveLength(2)
    expect(screen.getAllByText('规划').length).toBeGreaterThan(0)
    expect(screen.getAllByText('执行').length).toBeGreaterThan(0)
  })

  it('流式活动道同样平铺（无主从缩进）', () => {
    const s = useConversationStore.getState()
    s.ingest(reasoningMsg(1, 'planner', '分派'))
    s.appendLiveDelta('分析中…', 'executor')
    const { container } = render(<TimelineThread {...unfiltered} />)
    const liveRow = container.querySelector('[data-live-node]')
    expect(liveRow?.querySelector('.pl-6')).toBeFalsy()
  })

  // axe 实测（aria-hidden-focus）：流式正文按 Markdown 渲染，其中的 URL 是可聚焦链接；
  // 整条思考道曾被 aria-hidden，键盘能 Tab 进读屏「不存在」的内容。
  it('流式思考道不对读屏隐藏，内含链接可正常访问', () => {
    const s = useConversationStore.getState()
    s.appendLiveDelta('访问 http://192.168.71.25:38080/search 观察回显', 'executor')
    const { container } = render(<TimelineThread {...unfiltered} />)
    const live = container.querySelector('[data-live-node]')!
    expect(live.closest('[aria-hidden="true"]')).toBeNull()
    expect(live.querySelector('[aria-hidden="true"] a, [aria-hidden="true"] button')).toBeNull()
  })

  it('无思考道时不渲染活动节点', () => {
    const { container } = render(<TimelineThread {...unfiltered} />)
    expect(container.querySelector('[data-live-node]')).toBeFalsy()
  })

  it('人的消息走右侧指令块，不是智能体卡', () => {
    const s = useConversationStore.getState()
    s.ingest(userMsg(1, '扫这个目标'))
    const { container } = render(<TimelineThread {...unfiltered} />)
    const command = container.querySelector('[data-card="command"]') as HTMLElement
    expect(within(command).getByText('指令')).toBeTruthy()
    expect(within(command).getByText('扫这个目标')).toBeTruthy()
    expect(container.querySelector('[data-card="agent"]')).toBeNull()
  })

  it('智能体的一轮走智能体卡', () => {
    const s = useConversationStore.getState()
    s.ingest(userMsg(1, 'hi'))
    s.ingest(reasoningMsg(2, 'planner', '分析'))
    const { container } = render(<TimelineThread {...unfiltered} />)
    const card = container.querySelector('[data-card="agent"]') as HTMLElement
    expect(within(card).getByText('分析')).toBeTruthy()
  })
})

// 「任务在跑」的信号在顶栏：状态文字与逐秒走的耗时。轨迹里不再另放一枚「智能体工作中」——
// 与顶栏重复，占着轨迹最下面一行。
describe('轨迹里不重复「工作中」的指示', () => {
  it('任务在跑、哪怕此刻没有在途的卡，也不渲染指示', () => {
    useConversationStore.getState().reset()
    const { container } = render(<TimelineThread {...unfiltered} active />)
    expect(document.querySelector('[data-running-indicator]')).toBeNull()
    expect(within(container).queryByText('智能体工作中')).toBeNull()
  })
})

describe('task_status 节点渲染（renderCard 集成）', () => {
  it('completed 节点渲染居中状态卡（含报告字段）', async () => {
    const s = useConversationStore.getState()
    s.ingest({
      ...base, seq: 1, role: 'assistant', kind: 'event',
      metadata: { kind: 'task_status', status: 'completed', rounds: 11, findings: 2, ending: 'converged' } as TimelineEventMeta,
    })
    render(<TimelineThread {...unfiltered} />)
    await flush()
    expect(screen.getByText('任务完成')).toBeTruthy()
    expect(screen.getByText(/11 轮/)).toBeTruthy()
    expect(screen.getByText(/2 个发现/)).toBeTruthy()
  })

  it('aborted 节点渲染停止卡并清空全部活动道', async () => {
    const s = useConversationStore.getState()
    s.appendLiveDelta('执行中', 'executor')
    s.ingest({
      ...base, seq: 2, role: 'assistant', kind: 'event',
      metadata: { kind: 'task_status', status: 'aborted', ending: 'stopped' } as TimelineEventMeta,
    })
    render(<TimelineThread {...unfiltered} />)
    await flush()
    expect(screen.getByText('任务已停止')).toBeTruthy()
    expect(document.querySelector('[data-live-node]')).toBeNull()
  })
})

describe('一轮一张卡：工具调用归在它那一轮的结论名下', () => {
  beforeEach(() => useConversationStore.getState().reset())

  // 没有步记录的轮（标识上线之前落库的）：身份 → 工具调用 → 最后一步的内部思考 → 结论。
  it('一轮的卡：身份在最前，其后是工具调用，最后是结论', () => {
    const s = useConversationStore.getState()
    s.ingest(toolCallMsg(1, 'planner'))
    s.ingest(toolResultMsg(2, 'planner'))
    const concluded = reasoningMsg(3, 'planner', '规划完成')
    concluded.metadata = { ...concluded.metadata!, thinking: '先想一下' }
    s.ingest(concluded)
    const { container } = render(<TimelineThread {...unfiltered} />)
    const card = container.querySelector('[role="log"]') as HTMLElement
    const identity = within(card).getByText('规划')
    const tools = within(card).getByRole('button', { name: /1 次工具调用/ })
    const thinking = within(card).getByText('内部思考')
    const conclusion = within(card).getByText('规划完成')
    const before = (a: Element, b: Element) => (a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
    expect(before(identity, tools)).toBe(true)
    expect(before(tools, thinking)).toBe(true)
    expect(before(thinking, conclusion)).toBe(true)
    // 工具与结论同属这一张卡
    expect(container.querySelectorAll('.animate-slide-up')).toHaveLength(1)
  })

  // 一轮一步一步往下：每一步先是它想了什么（内部思考与正文），再是它为此调起的工具；最后一步的
  // 思考与结论排在末尾。工具读起来有来由——它属于它前面那一步的思考。
  it('每一步的思考排在它调起的工具之前，结论在最后', () => {
    const s = useConversationStore.getState()
    const inStep = (m: Message, step: string) => {
      m.metadata = { ...m.metadata!, round_id: 'r', step_id: step }
      return m
    }
    const stepMsg = (seq: number, step: string, text: string, thinking: string): Message =>
      ({
        seq,
        role: 'assistant',
        kind: 'event',
        ...base,
        content: text,
        metadata: { kind: 'step', agent_name: 'executor', round_id: 'r', step_id: step, thinking },
      }) as Message
    s.ingest(stepMsg(1, 's1', '先看登录入口', '要确认入口在哪'))
    s.ingest(inStep(toolCallMsg(2, 'executor'), 's1'))
    s.ingest(inStep(toolResultMsg(3, 'executor'), 's1'))
    s.ingest(stepMsg(4, 's2', '再看接口文档', ''))
    s.ingest(inStep(toolCallMsg(5, 'executor'), 's2'))
    s.ingest(inStep(toolCallMsg(6, 'executor'), 's2'))
    const final = reasoningMsg(7, 'executor', '执行完成')
    final.metadata = { ...final.metadata!, round_id: 'r' }
    s.ingest(final)
    const { container } = render(<TimelineThread {...unfiltered} />)
    expect(container.querySelectorAll('.animate-slide-up')).toHaveLength(1)
    const card = container.querySelector('[role="log"]') as HTMLElement
    const order = [
      within(card).getByText('先看登录入口'),
      within(card).getByRole('button', { name: /1 次工具调用/ }),
      within(card).getByText('再看接口文档'),
      within(card).getByRole('button', { name: /2 次工具调用/ }),
      within(card).getByText('执行完成'),
    ]
    for (let i = 1; i < order.length; i++) {
      expect(order[i - 1].compareDocumentPosition(order[i]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    }
    expect(within(card).getAllByText('内部思考')).toHaveLength(1) // 只有第一步写了思考
  })

  it('同一智能体并行的两轮各领各的工具事件（按轮次标识）', () => {
    const s = useConversationStore.getState()
    const inRound = (m: Message, id: string) => {
      m.metadata!.round_id = id
      return m
    }
    s.ingest(inRound(toolCallMsg(1, 'executor'), 'a'))
    s.ingest(inRound(toolCallMsg(2, 'executor'), 'b'))
    s.ingest(inRound(toolCallMsg(3, 'executor'), 'b'))
    s.ingest(inRound(toolResultMsg(4, 'executor'), 'b'))
    s.ingest(inRound(reasoningMsg(5, 'executor', '动作 A 完成'), 'a'))
    const { container } = render(<TimelineThread {...unfiltered} active />)
    const [concluded, inFlight] = [...container.querySelectorAll('.animate-slide-up')] as HTMLElement[]
    // 先出终稿的 a 轮只领走自己的 1 次调用；b 轮的调用不因为同属执行者而被算进来
    expect(within(concluded!).getByRole('button', { name: /1 次工具调用/ })).toBeTruthy()
    expect(within(concluded!).getByText(/动作 A 完成/)).toBeTruthy()
    expect(within(inFlight!).getByRole('button', { name: /2 次工具调用/ })).toBeTruthy()
    expect(within(inFlight!).queryByText(/动作 A 完成/)).toBeNull()
  })

  // 在途的轮一轮一张卡（和出了终稿的轮同一口径）；流式思考按智能体合道、分不清属于哪一轮，
  // 单独成卡排在它后面。曾把同一智能体在途的几轮并进一张卡、出了终稿再拆开——几轮并行时先合后分。
  it('在途的轮与同一智能体的流式道各成一张卡，流式道在后', () => {
    const s = useConversationStore.getState()
    s.ingest(toolCallMsg(1, 'executor'))
    s.appendLiveDelta('正在探测目标…', 'executor')
    const { container } = render(<TimelineThread {...unfiltered} active />)
    const live = container.querySelectorAll('[data-live-node]')
    expect(live).toHaveLength(1)
    const stream = live[0] as HTMLElement
    expect(within(stream).queryByRole('button', { name: /1 次工具调用/ })).toBeNull()
    expect(stream.querySelector('[data-card="reasoning"]')).toBeTruthy() // 流式思考的正文
    const round = screen.getByRole('button', { name: /1 次工具调用/ }).closest('.animate-slide-up') as HTMLElement
    expect(round).toBeTruthy()
    expect(round.contains(stream)).toBe(false)
    expect(round.compareDocumentPosition(stream) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  it('同一智能体并行在途的几轮各成一张卡，不并进同一张', () => {
    const s = useConversationStore.getState()
    const inRound = (m: Message, id: string) => {
      m.metadata!.round_id = id
      return m
    }
    s.ingest(inRound(toolCallMsg(1, 'executor'), 'a'))
    s.ingest(inRound(toolCallMsg(2, 'executor'), 'b'))
    s.ingest(inRound(toolCallMsg(3, 'executor'), 'b'))
    const { container } = render(<TimelineThread {...unfiltered} active />)
    const cards = [...container.querySelectorAll('.animate-slide-up')]
    expect(cards).toHaveLength(2)
    expect(within(cards[0] as HTMLElement).getByRole('button', { name: /1 次工具调用/ })).toBeTruthy()
    expect(within(cards[1] as HTMLElement).getByRole('button', { name: /2 次工具调用/ })).toBeTruthy()
  })

  it('展开状态在一轮出终稿后保留（折叠组换了位置，正在读的内容不折回去）', async () => {
    const user = userEvent.setup()
    const s = useConversationStore.getState()
    s.ingest(toolCallMsg(1, 'executor'))
    const { rerender } = render(<TimelineThread {...unfiltered} active />)
    await user.click(screen.getByRole('button', { name: /1 次工具调用/ }))
    expect(screen.getByText('command_run')).toBeTruthy() // 展开后露出调用卡

    act(() => useConversationStore.getState().ingest(reasoningMsg(2, 'executor', '执行完成')))
    rerender(<TimelineThread {...unfiltered} active />)
    expect(screen.getByRole('button', { name: /1 次工具调用/ }).getAttribute('aria-expanded')).toBe('true')
    expect(screen.getByText('执行完成')).toBeTruthy()
  })

  it('任务结束后仍没有终稿的轮，身份行写明它没有结论', () => {
    const s = useConversationStore.getState()
    s.ingest(toolCallMsg(1, 'executor'))
    s.ingest(toolResultMsg(2, 'executor'))
    render(<TimelineThread {...unfiltered} />)
    expect(screen.getByText('未见终稿')).toBeTruthy()
  })

  it('任务续接后旧轮仍留在任务完成之前，只有新轮显示为在途', () => {
    const s = useConversationStore.getState()
    s.ingest(toolCallMsg(1, 'executor'))
    s.ingest({
      seq: 2,
      role: 'assistant',
      kind: 'event',
      ...base,
      metadata: { kind: 'task_status', status: 'completed', rounds: 1, findings: 0 } as TimelineEventMeta,
    } as Message)
    const before = (a: Element, b: Element) => (a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
    const { rerender } = render(<TimelineThread {...unfiltered} />)
    expect(before(screen.getByText('未见终稿'), screen.getByText('任务完成'))).toBe(true)
    rerender(<TimelineThread {...unfiltered} active />)
    expect(screen.queryByText('推理中')).toBeNull()
    expect(screen.queryByText('执行中…')).toBeNull()
    act(() => s.ingest(toolCallMsg(3, 'executor')))
    expect(before(screen.getByText('未见终稿'), screen.getByText('任务完成'))).toBe(true)
    expect(before(screen.getByText('任务完成'), screen.getByText('推理中'))).toBe(true)
    expect(screen.getAllByText('执行中…')).toHaveLength(1)
  })
})

// 一条发现是「评估者坐实了一条主张」这个事实的可见形态：由复现门在晋升时发出，事件里记的就是
// 评估者。它归评估者——筛选评估者时出现、计入它的条目数，筛选别的智能体时不出现。
// 卡本身不套 agent 卡：它按严重度着色，套上会多出一个头像、把结论与发现混成一种东西。
describe('坐实的发现归评估者', () => {
  beforeEach(() => useConversationStore.getState().reset())

  const finding = (seq: number): Message =>
    ({
      ...base,
      seq,
      role: 'assistant',
      kind: 'event',
      content: '',
      metadata: { kind: 'finding', agent_name: 'evaluator', summary: '登录页缺少安全响应头', severity: 'low', host: 'example.com', target: 'https://example.com/' },
    }) as Message

  it('发现卡不套 agent 卡、不带头像', () => {
    useConversationStore.getState().ingest(finding(1))
    const { container } = render(<TimelineThread {...unfiltered} />)
    expect(container.querySelector('[data-card="finding"]')).toBeTruthy()
    expect(container.querySelector('.animate-slide-up')).toBeNull()
  })

  it('筛选评估者：发现出现，并计入它的条目数', () => {
    const s = useConversationStore.getState()
    s.ingest(finding(1))
    s.ingest(finding(2))
    s.ingest(reasoningMsg(3, 'evaluator', '评估结论：坐实'))
    render(<TimelineThread {...unfiltered} agents={['evaluator']} />)
    expect(document.querySelectorAll('[data-card="finding"]').length).toBe(2)
    expect(screen.getByText(/评估结论：坐实/)).toBeTruthy()
    expect(screen.getByRole('button', { name: /^评估\s*3，工具调用\s*0$/ })).toBeTruthy()
  })

  it('筛选别的智能体：发现不出现（它不是任何一段工作的共同上下文）', () => {
    const s = useConversationStore.getState()
    s.ingest(finding(1))
    s.ingest(toolCallMsg(2, 'executor'))
    render(<TimelineThread {...unfiltered} agents={['executor']} />)
    expect(document.querySelector('[data-card="finding"]')).toBeNull()
    // 执行者的这一轮照旧在；评估者的条目数里含这条发现
    expect(screen.getByText(/1 次工具调用/)).toBeTruthy()
    expect(screen.getByRole('button', { name: /^评估\s*1，工具调用\s*0$/ })).toBeTruthy()
  })

  it('真正的系统节点在各个筛选下都留着', () => {
    const s = useConversationStore.getState()
    s.ingest(userMsg(1, '开始'))
    s.ingest({
      ...base,
      seq: 2,
      role: 'assistant',
      kind: 'event',
      metadata: { kind: 'task_status', status: 'completed' } as TimelineEventMeta,
    })
    s.ingest(toolCallMsg(3, 'monitor'))
    render(<TimelineThread {...unfiltered} agents={['monitor']} />)
    expect(screen.getByText('开始')).toBeTruthy()
    expect(screen.getByText('任务完成')).toBeTruthy()
  })
})

describe('按智能体筛选', () => {
  beforeEach(() => useConversationStore.getState().reset())
  const group = () => screen.getByRole('search', { name: /^按智能体筛选/ })

  it('每个出现过的智能体一枚身份胶囊，带条目数和工具调用数（在途的轮都算）', () => {
    const s = useConversationStore.getState()
    s.ingest(userMsg(1, '开始'))
    s.ingest(reasoningMsg(2, 'planner', '规划'))
    s.ingest(reasoningMsg(3, 'executor', '执行 A'))
    s.ingest(toolCallMsg(4, 'executor'))
    render(<TimelineThread {...unfiltered} />)
    expect(within(group()).getByRole('button', { name: /^规划\s*1，工具调用\s*0$/ })).toBeTruthy()
    expect(within(group()).getByRole('button', { name: /^执行\s*2，工具调用\s*1$/ })).toBeTruthy()
    // 两个数的含义写在区域名里，读屏进到这一区就听得到
    expect(group().getAttribute('aria-label')).toContain('依次是条目数和工具调用数')
  })

  it('没有智能体参与过的对话（普通会话）不放筛选', () => {
    useConversationStore.getState().ingest(userMsg(1, '你好'))
    render(<TimelineThread {...unfiltered} />)
    expect(screen.queryByRole('search', { name: '按智能体筛选' })).toBeNull()
  })

  it('只选一个：其余智能体的卡与流式道隐去，人的指令留着', () => {
    const s = useConversationStore.getState()
    s.ingest(userMsg(1, '开始'))
    s.ingest(reasoningMsg(2, 'planner', '规划者的结论'))
    s.ingest(reasoningMsg(3, 'executor', '执行 A'))
    s.appendLiveDelta('评估中…', 'evaluator')
    render(<TimelineThread {...unfiltered} agents={['executor']} />)
    expect(screen.getByText('开始')).toBeTruthy()
    expect(screen.getByText(/执行 A/)).toBeTruthy()
    expect(screen.queryByText(/规划者的结论/)).toBeNull()
    expect(document.querySelector('[data-live-node]')).toBeNull()
    expect(within(group()).getByRole('button', { name: /^执行\s*1，工具调用\s*0$/ }).getAttribute('aria-pressed')).toBe('true')
    expect(within(group()).getByRole('button', { name: /^规划\s*1，工具调用\s*0$/ }).getAttribute('aria-pressed')).toBe('false')
  })

  it('多选：选中的都留着，没选的隐去', () => {
    const s = useConversationStore.getState()
    s.ingest(userMsg(1, '开始'))
    s.ingest(reasoningMsg(2, 'planner', '规划者的结论'))
    s.ingest(reasoningMsg(3, 'executor', '执行 A'))
    s.ingest(reasoningMsg(4, 'monitor', '监察结论'))
    render(<TimelineThread {...unfiltered} agents={['executor', 'planner']} />)
    expect(screen.getByText(/规划者的结论/)).toBeTruthy()
    expect(screen.getByText(/执行 A/)).toBeTruthy()
    expect(screen.queryByText(/监察结论/)).toBeNull()
  })

  it('带着这个对话里没有的智能体进来时，筛选不生效', () => {
    useConversationStore.getState().ingest(reasoningMsg(1, 'executor', '执行 A'))
    render(<TimelineThread {...unfiltered} agents={['monitor']} />)
    expect(screen.getByText(/执行 A/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: '清空筛选' })).toBeNull()
  })

  it('点胶囊是多选的取舍：点没选中的是加上，点选中的是去掉；清空筛选交回空', async () => {
    const user = userEvent.setup()
    const onAgentsChange = vi.fn()
    const s = useConversationStore.getState()
    s.ingest(reasoningMsg(1, 'executor', '执行 A'))
    s.ingest(reasoningMsg(2, 'planner', '规划'))
    const { rerender } = render(<TimelineThread agents={[]} onAgentsChange={onAgentsChange} />)
    await user.click(within(group()).getByRole('button', { name: /^执行\s*1，工具调用\s*0$/ }))
    expect(onAgentsChange).toHaveBeenLastCalledWith(['executor'])

    rerender(<TimelineThread agents={['executor']} onAgentsChange={onAgentsChange} />)
    await user.click(within(group()).getByRole('button', { name: /^规划\s*1，工具调用\s*0$/ }))
    expect(onAgentsChange).toHaveBeenLastCalledWith(['executor', 'planner'])

    rerender(<TimelineThread agents={['executor', 'planner']} onAgentsChange={onAgentsChange} />)
    await user.click(within(group()).getByRole('button', { name: /^执行\s*1，工具调用\s*0$/ }))
    expect(onAgentsChange).toHaveBeenLastCalledWith(['planner'])

    rerender(<TimelineThread agents={['planner']} onAgentsChange={onAgentsChange} />)
    await user.click(screen.getByRole('button', { name: '清空筛选' }))
    expect(onAgentsChange).toHaveBeenLastCalledWith([])
  })
})


describe('群消息与工作记录', () => {
  const discussion = (seq: number, actor: string, content: string, reply_to?: number): Message => ({
    ...userMsg(seq, content), kind: 'event',
    metadata: { kind: 'discussion', actor, mentions: ['planner'], reply_to } as TimelineEventMeta,
  })
  const group = {
    owner: 'alice', owner_duty: '发起工作、参与交流、管理群公告、作出正式决定', can_manage: true, version: 1, announcement: null,
    members: [{ code: 'planner' as const, name: '小林', description: '' }],
  }
  function show(...messages: Message[]) {
    messages.forEach(useConversationStore.getState().ingest)
    return render(
      <WorkgroupContext.Provider value={{ id: 'c', group }}>
        <TimelineThread {...unfiltered} />
      </WorkgroupContext.Provider>,
    )
  }
  beforeEach(() => {
    useConversationStore.getState().reset()
    useAuthStore.getState().setAccount('alice')
  })
  afterEach(() => {
    vi.restoreAllMocks()
    act(() => useAuthStore.getState().clear())
  })

  it('普通消息与讨论按真实作者署名，不把历史指令当成本人，不给他人的讨论显示撤回', () => {
    const other = discussion(3, 'bob', '同事发言')
    other.metadata!.mentions = ['all']
    show(userMsg(1, '历史'), { ...userMsg(2, '请帮忙'), metadata: { actor: 'alice', mentions: ['assistant'] } as TimelineEventMeta }, other)
    const log = within(screen.getByRole('log'))
    expect(log.getByText('未知作者')).toBeTruthy()
    expect(log.getByText('你')).toBeTruthy()
    expect(log.getByText('群主')).toBeTruthy()
    expect(log.getByText('@助手')).toBeTruthy()
    expect(log.getByText('bob')).toBeTruthy()
    expect(log.getByText('@所有人')).toBeTruthy()
    expect(log.queryByRole('button', { name: '撤回' })).toBeNull()
  })

  it('公告与未知事件都不是助手回答，不产生回复按钮', () => {
    show(...['announcement', 'future', null].map((kind, i) => ({
      ...reasoningMsg(i + 1, 'assistant'), content: `通知${i}`, metadata: kind ? { kind } as TimelineEventMeta : null,
    })))
    expect(screen.getByText('系统通知')).toBeTruthy()
    expect(screen.getAllByText('未知事件')).toHaveLength(2)
    expect(screen.queryByText('答复')).toBeNull()
    expect(screen.queryByRole('button', { name: '回复' })).toBeNull()
  })

  // 系统的提示（回答没能生成、要求没能写进任务、成员没能回应）是系统落下的：居中一条，不带任何成员的身份，
  // 也不算谁发过言——系统的话不冒充助手的回答。
  it('系统的提示居中显示，不挂在助手或任何成员名下', () => {
    show(
      userMsg(1, '现在进度如何'),
      { ...reasoningMsg(2, 'assistant'), content: '（回答生成失败，请重试）', metadata: { kind: 'notice' } as TimelineEventMeta },
    )
    const card = document.querySelector<HTMLElement>('[data-card="notice"]')!
    expect(within(card).getByText('提示')).toBeTruthy()
    expect(within(card).getByText('（回答生成失败，请重试）')).toBeTruthy()
    expect(card.querySelector('[data-card="agent"]')).toBeNull()
    expect(screen.queryByText('答复')).toBeNull()
    // 唯一的回复按钮是那句提问自己的
    expect(screen.getAllByRole('button', { name: '回复' })).toHaveLength(1)
    expect(screen.queryByRole('button', { name: /^助手/ })).toBeNull()
  })

  // 来自群消息的回执（追加要求、指派动作、请复核）带回到原消息的入口：回执说的是哪句话办成的，点得回去。
  // 不是从群里来的回执（任务页上做的调整）没有这个入口。
  it('来自群消息的回执带着回到原消息的入口，点了定位到那句话', async () => {
    const receipt = (seq: number, op: string, message_seq?: number): Message => ({
      ...userMsg(seq, '补充要求：再看一下找回密码页'), kind: 'event',
      metadata: { kind: 'steering', op, message_seq } as TimelineEventMeta,
    })
    const mine = (seq: number, content: string): Message => ({ ...userMsg(seq, content), metadata: { actor: 'alice' } as TimelineEventMeta })
    show(mine(1, '再看一下找回密码页'), receipt(2, 'goal_appended', 1), receipt(3, 'goal_adjusted'))
    expect(screen.getByText('已追加到任务目标')).toBeTruthy()
    expect(screen.getByText('目标已调整')).toBeTruthy()
    const back = screen.getByRole('button', { name: '回到原消息：你' })
    expect(back).toHaveTextContent('来自 你 的消息')
    // 任务页上做的调整不是从群消息来的，没有这个入口
    expect(screen.getAllByRole('button', { name: /回到原消息/ })).toHaveLength(1)
    await userEvent.click(back)
    expect(document.activeElement?.getAttribute('data-message-seq')).toBe('1')
  })

  it('工作可简读摘要并展开原过程，讨论不重置轮次，结果与结局不混入工作轮', async () => {
    const user = userEvent.setup()
    show(reasoningMsg(1, 'planner', '第一份'), discussion(2, 'bob', '群内意见'), toolCallMsg(3, 'planner'),
      reasoningMsg(4, 'planner', '第二份'))
    expect(screen.getByText('第 2 轮')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: /1 次工具调用/ }))
    await user.click(screen.getByRole('button', { name: '讨论' }))
    expect(screen.getByText('群内意见')).toBeTruthy()
    expect(screen.getByText('@小林')).toBeTruthy()
    expect(screen.queryByText('第二份')).toBeNull()
    await user.click(screen.getByRole('button', { name: '结果与结局' }))
    expect(screen.queryByText('第二份')).toBeNull()
    expect(screen.getByText('当前视图暂无消息')).toBeTruthy()
    expect(screen.queryByText('群内意见')).toBeNull()
    await user.click(screen.getByRole('button', { name: '工作' }))
    expect(screen.getByText('第二份')).toBeTruthy()
    expect(screen.queryByRole('button', { name: /1 次工具调用/ })).toBeNull()
    await user.click(screen.getByRole('button', { name: /工作过程/ }))
    expect(screen.getByRole('button', { name: /1 次工具调用/ }).getAttribute('aria-expanded')).toBe('true')
    expect(screen.queryByText('群内意见')).toBeNull()
  })

  it('从讨论跳回被视图隐藏的工作报告；所有可回复的卡只发当前群与序号', async () => {
    const user = userEvent.setup()
    show(userMsg(1, '问题'), reasoningMsg(2, 'planner', '周报'), discussion(3, 'alice', '收到', 2),
      { ...userMsg(4, '答复内容'), role: 'assistant' })
    await user.click(screen.getByRole('button', { name: '讨论' }))
    await user.click(screen.getByRole('button', { name: /跳到原消息：小林 · 工作记录 · 周报/ }))
    expect(document.activeElement?.getAttribute('data-message-seq')).toBe('2')
    const details: unknown[] = []
    const onReply = (e: Event) => details.push((e as CustomEvent).detail)
    window.addEventListener('workgroup:reply', onReply)
    try {
      for (const button of screen.getAllByRole('button', { name: '回复' })) await user.click(button)
      expect(details).toEqual([1, 2, 3, 4].map((seq) => ({ conversationId: 'c', seq })))
    } finally {
      window.removeEventListener('workgroup:reply', onReply)
    }
  })

  it('话题按回复链汇总，不收录旁支；撤回中间消息不会断链，也不会保留原文', async () => {
    const user = userEvent.setup()
    show(userMsg(1, '讨论范围'), discussion(2, 'alice', '中间的发言', 1), userMsg(3, '不属于本话题'),
      discussion(4, 'bob', '嵌套回复', 2), discussion(5, 'alice', '直接回复', 1))
    await user.click(screen.getAllByRole('button', { name: '查看话题 · 3 条回复' })[1])
    const panel = within(screen.getByRole('dialog'))
    expect(panel.getByText('讨论范围')).toBeTruthy()
    expect(panel.getByText('嵌套回复')).toBeTruthy()
    expect(panel.queryByText('不属于本话题')).toBeNull()
    act(() => {
      const m = discussion(6, 'alice', '')
      useConversationStore.getState().ingest({ ...m, metadata: { kind: 'withdrawal', target_seq: 2 } as TimelineEventMeta })
      useConversationStore.getState().ingest(discussion(7, 'bob', '后来追加', 4))
    })
    expect(panel.getByText('话题 · 4 条回复')).toBeTruthy()
    expect(panel.queryByText('中间的发言')).toBeNull()
    expect(panel.getByText('消息已撤回')).toBeTruthy()
    expect(panel.getByText('后来追加')).toBeTruthy()
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('撤回失败保留正文并提示；成功后原文与引用同步消失', async () => {
    const user = userEvent.setup()
    const error = vi.spyOn(toast, 'error').mockImplementation(() => {})
    const withdraw = vi.spyOn(conversations, 'withdrawDiscussion').mockRejectedValueOnce(new Error('未能撤回')).mockResolvedValue({
      ...userMsg(3, ''), kind: 'event', metadata: { kind: 'withdrawal', target_seq: 1 } as TimelineEventMeta,
    })
    show(discussion(1, 'alice', '需要撤回的内容'), discussion(2, 'bob', '引用', 1))
    await user.click(screen.getByRole('button', { name: '撤回' }))
    expect(error).toHaveBeenCalledWith('未能撤回')
    expect(screen.getByText('需要撤回的内容')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '撤回' }))
    expect(withdraw).toHaveBeenCalledWith('c', 1)
    expect(screen.getByText('消息已撤回')).toBeTruthy()
    expect(screen.queryByText(/需要撤回的内容/)).toBeNull()
    expect(screen.queryByRole('button', { name: '撤回' })).toBeNull()
  })
})

// 助手回答里的出处标注（〔#序号〕）是给人点回原消息的：链接文字是原消息的作者，认不出的序号原样留着。
describe('助手回答的出处', () => {
  beforeEach(() => useConversationStore.getState().reset())

  it('〔#序号〕换成原消息作者的链接，点一下定位到原消息；认不出的序号原样留着', async () => {
    const s = useConversationStore.getState()
    s.ingest(reasoningMsg(2, 'executor', '导出共 126 条，页面统计 128 条。'))
    s.ingest({ ...base, seq: 3, role: 'assistant', kind: 'message', content: '执行者报告导出 126 条，比页面统计少 2 条。〔#2〕另有一处出处已不在。〔#999〕', metadata: null })
    render(<TimelineThread {...unfiltered} />)

    const link = screen.getByRole('link', { name: '［执行 · 工作记录］' })
    expect(link.getAttribute('href')).toBe('#msg-2')
    expect(screen.getByText(/〔#999〕/)).toBeTruthy()
    expect(screen.queryByRole('link', { name: /999/ })).toBeNull()

    await userEvent.click(link)
    expect(document.querySelector('[data-message-seq="2"]')).toBe(document.activeElement)
  })
})

// 助手每条回答的身份行上写着它用的模型：同一份会话里换过模型时，看得出哪条是谁答的。
describe('助手回答用的模型', () => {
  beforeEach(() => useConversationStore.getState().reset())

  it('显示落回答时记下的显示名；没记显示名的用模型名；没记模型的老回答不标', () => {
    const s = useConversationStore.getState()
    const answer = (seq: number, content: string, model?: { code: string; id: string; name?: string }) =>
      ({ ...base, seq, role: 'assistant', kind: 'message', content, metadata: model ? { model } : null }) as Message
    s.ingest(userMsg(1, '问一句'))
    s.ingest(answer(2, '第一条回答', { code: 'glm', id: 'glm-5.3-flash', name: 'GLM 5.3 Flash' }))
    s.ingest(answer(3, '第二条回答', { code: 'ds', id: 'deepseek-v4' }))
    s.ingest(answer(4, '没记模型的老回答'))
    render(<TimelineThread {...unfiltered} />)

    expect(screen.getByText('GLM 5.3 Flash')).toBeTruthy()
    expect(screen.getByText('deepseek-v4')).toBeTruthy()
    // 只有记了模型的两条有标签
    expect(screen.getAllByText(/GLM 5.3 Flash|deepseek-v4/)).toHaveLength(2)
  })
})

// 消息与工作项的关联：人发的消息可以引用探索图上的节点，一轮结论归属它在做的那件事，坐实的发现
// 可以就地讨论——都落成「点开到图上的那个节点」的链接与回复。
describe('消息与工作项的关联', () => {
  const action = '11111111-1111-4111-8111-111111111111'
  const hypothesis = '22222222-2222-4222-8222-222222222222'
  const ref = { node_id: action, kind: 'action', title: '导出订单' }
  function show(...messages: Message[]) {
    messages.forEach(useConversationStore.getState().ingest)
    return render(<MemoryRouter><TimelineThread {...unfiltered} /></MemoryRouter>)
  }
  beforeEach(() => {
    useConversationStore.getState().reset()
    useAuthStore.getState().setAccount('alice')
  })
  afterEach(() => act(() => useAuthStore.getState().clear()))

  it('消息引用的工作项在正文后排成芯片，点开到图上的那个节点', () => {
    show({ ...userMsg(1, '这一步的结论是怎么得到的'), metadata: { actor: 'alice', refs: [ref] } as TimelineEventMeta })
    const chip = screen.getByRole('link', { name: /导出订单/ })
    expect(chip.getAttribute('href')).toBe(`/exploration-graph?conversation=c&selected=${action}`)
    expect(within(chip).getByText('动作')).toBeTruthy()
  })

  it('一轮结论归属的工作项写在身份行：执行者的动作、评估者验证的假设；对着整张图的轮没有', () => {
    const execution = reasoningMsg(2, 'executor', '导出完成')
    execution.metadata = { ...execution.metadata!, subject: { kind: 'action', id: action, title: '导出订单' } } as TimelineEventMeta
    const verdict = reasoningMsg(3, 'evaluator', '假设成立')
    verdict.metadata = { ...verdict.metadata!, subject: { kind: 'hypothesis', id: hypothesis, title: '导出接口未校验权限' } } as TimelineEventMeta
    show(userMsg(1, '开始'), execution, verdict, reasoningMsg(4, 'planner', '先看导出页'))

    expect(screen.getByRole('link', { name: /导出订单/ }).getAttribute('href')).toBe(`/exploration-graph?conversation=c&selected=${action}`)
    const chip = screen.getByRole('link', { name: /导出接口未校验权限/ })
    expect(chip.getAttribute('href')).toBe(`/exploration-graph?conversation=c&selected=${hypothesis}`)
    expect(within(chip).getByText('假设')).toBeTruthy()
    const planning = screen.getByText('先看导出页').closest('[data-card="agent"]') as HTMLElement
    expect(within(planning).queryByRole('link')).toBeNull()
  })

  it('坐实的发现可以回复，回复与它串成话题；话题里写发现的标题，回复引用的工作项也在', async () => {
    const user = userEvent.setup()
    const finding: Message = {
      ...base, seq: 2, role: 'assistant', kind: 'event',
      metadata: { kind: 'finding', summary: '导出接口未校验权限', severity: 'high' } as TimelineEventMeta,
    }
    const reply: Message = {
      ...userMsg(3, '要复现一下吗'), kind: 'event',
      metadata: { kind: 'discussion', actor: 'bob', mentions: ['planner'], reply_to: 2, refs: [ref] } as TimelineEventMeta,
    }
    show(userMsg(1, '开始'), finding, reply)
    // 发现卡与回复它的讨论各有一枚话题按钮（同一串）
    expect(screen.getAllByRole('button', { name: '查看话题 · 1 条回复' })).toHaveLength(2)
    const findingCard = screen.getByText('导出接口未校验权限').closest('[data-message-seq="2"]') as HTMLElement
    expect(within(findingCard).getByRole('button', { name: '回复' })).toBeTruthy()

    expect(screen.getByRole('button', { name: /跳到原消息：.*正式结果 · 导出接口未校验权限/ })).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '结果与结局' }))
    expect(screen.queryByText('要复现一下吗')).toBeNull()
    await user.click(screen.getByRole('button', { name: '查看话题 · 1 条回复' }))
    const panel = within(screen.getByRole('dialog'))
    expect(panel.getByText('导出接口未校验权限')).toBeTruthy()
    expect(panel.getByText('原消息')).toBeTruthy()
    expect(panel.getByRole('link', { name: /导出订单/ }).getAttribute('href')).toBe(`/exploration-graph?conversation=c&selected=${action}`)
  })
})

describe('工作群里的点名、回应与发言', () => {
  beforeEach(() => useConversationStore.getState().reset())
  const speechMsg = (seq: number, agent: string, content: string, extra: Record<string, unknown> = {}): Message =>
    ({ seq, role: 'assistant', kind: 'event', ...base, content, metadata: { kind: 'discussion', agent_name: agent, ...extra } }) as Message
  const respondMsg = (seq: number, agent: string, replyTo: number, text: string): Message =>
    ({ seq, role: 'assistant', kind: 'event', ...base, metadata: { kind: 'reasoning', agent_name: agent, reply_to: replyTo, text, round_id: 'r' + seq } }) as Message

  it('问助手时点到工作成员的消息：写明问的是谁，不标「指令」；自动识别下点名的才是指令', () => {
    const s = useConversationStore.getState()
    s.ingest({ ...userMsg(1, '@规划者 为什么先测登录页'), metadata: { ask_only: true, mentions: ['planner'] } as unknown as TimelineEventMeta })
    s.ingest(userMsg(2, '@执行者 去看一下登录页'))
    render(<TimelineThread {...unfiltered} />)
    expect(screen.getAllByText('@规划')).toHaveLength(1)
    expect(screen.getAllByText('指令')).toHaveLength(1)
  })

  it('自动识别的消息照实际处理标「指令」「提问」或「未处理」：没有结论的不标指令', () => {
    const s = useConversationStore.getState()
    s.ingest(userMsg(1, '现在进度如何'))
    s.ingest({ ...userMsg(1, '现在进度如何'), metadata: { intent: 'ask' } as unknown as TimelineEventMeta })
    s.ingest({ ...userMsg(2, '去看一下登录页'), metadata: { intent: 'action' } as unknown as TimelineEventMeta })
    s.ingest({ ...userMsg(3, '那个弄一下'), metadata: { intent: 'undetermined' } as unknown as TimelineEventMeta })
    render(<TimelineThread {...unfiltered} />)
    expect(screen.getAllByText('提问')).toHaveLength(1)
    expect(screen.getAllByText('指令')).toHaveLength(1)
    expect(screen.getAllByText('未处理')).toHaveLength(1)
  })

  it('成员的发言是一张发言卡：谁、说给谁、说了什么；不是一轮工作，没有轮号', () => {
    const s = useConversationStore.getState()
    s.ingest(speechMsg(1, 'executor', '登录页有验证码，字典跑不动。', { mentions: ['planner'] }))
    render(<TimelineThread {...unfiltered} />)
    expect(screen.getByText('登录页有验证码，字典跑不动。')).toBeTruthy()
    expect(screen.getByText('发言')).toBeTruthy()
    expect(screen.getByText('@规划')).toBeTruthy()
    expect(screen.queryByText(/第 \d+ 轮/)).toBeNull()
    expect(screen.getByRole('button', { name: '回复' })).toBeTruthy()
  })

  it('求答带处境：等待回应 → 已回应（同一条消息的更新替换原消息）', () => {
    const s = useConversationStore.getState()
    s.ingest(speechMsg(1, 'executor', '换不换入口？', { ask: { state: 'waiting' } }))
    render(<TimelineThread {...unfiltered} />)
    expect(screen.getByText('求答')).toBeTruthy()
    expect(screen.getByText('等待回应')).toBeTruthy()
    act(() => s.ingest(speechMsg(1, 'executor', '换不换入口？', { ask: { state: 'closed', outcome: 'answered' } })))
    expect(screen.getByText('已回应')).toBeTruthy()
    expect(screen.queryByText('等待回应')).toBeNull()
    expect(screen.getAllByText('换不换入口？')).toHaveLength(1)
  })

  it('无人回应与已中断各有一枚标签', () => {
    const s = useConversationStore.getState()
    s.ingest(speechMsg(1, 'executor', '先看哪里？', { ask: { state: 'closed', outcome: 'unanswered' } }))
    s.ingest(speechMsg(2, 'executor', '换不换入口？', { ask: { state: 'closed', outcome: 'abandoned' } }))
    render(<TimelineThread {...unfiltered} />)
    expect(screen.getByText('无人回应')).toBeTruthy()
    expect(screen.getByText('已中断')).toBeTruthy()
  })

  it('被点名之后的回应轮：身份行写「回应」，不占轮号，带回到原消息的入口，话题串到原消息', async () => {
    const s = useConversationStore.getState()
    s.ingest(userMsg(1, '@规划者 为什么先测登录页'))
    s.ingest(respondMsg(2, 'planner', 1, '按目标，登录页是第一项。'))
    s.ingest(reasoningMsg(3, 'executor', '已认领动作'))
    render(<TimelineThread {...unfiltered} />)
    expect(screen.getByText('回应')).toBeTruthy()
    expect(screen.getByText('按目标，登录页是第一项。')).toBeTruthy()
    expect(screen.getAllByText(/第 \d+ 轮/)).toHaveLength(1)
    expect(screen.getByText('第 1 轮')).toBeTruthy()
    expect(screen.getByRole('button', { name: /回到原消息/ })).toBeTruthy()
    // 原消息下串起这一条回应：话题入口在原消息上，也在回应卡上
    expect(screen.getAllByRole('button', { name: '查看话题 · 1 条回复' })).toHaveLength(2)
    await userEvent.click(screen.getByRole('button', { name: /回到原消息/ }))
    expect(screen.getByText('@规划者 为什么先测登录页')).toBeTruthy()
  })
})
