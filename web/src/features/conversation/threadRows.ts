import type { Message } from '@/api/types'
import { KNOWN_CALL_ROLES } from '@/lib/agentColor'
import { classifyMessage, isRespondRound, isRoundProcess } from './messageKind'

// threadRows：把有序消息流整理成可渲染的「行」——TimelineThread（活动时间轴）消费这份整理结果，
// 整理逻辑与渲染解耦，便于独立测试。
//
// 行有四种：
//   - divider：按天插入的日期分隔；
//   - msg：user / assistant / reasoning / task_status 各自一行。reasoning 是一个 agent 一轮的终稿，
//     这一轮的过程（每一步的思考 step 与它调起的工具 tool-call / tool-result）归在它名下（process）：
//     一张卡里一步一步往下——想了什么、为此调了哪些工具——最后才是结论（按步分组见 groupSteps）；
//     被点名之后的回应轮（带 reply_to）也是 reasoning，只是不编入轮号——轮号数的是任务自指令以来
//     的工作，回应是群里的答问；
//   - round：还在等终稿的轮，排在全部 msg 行之后；
//   - history：已被中断或挂起、只有过程的历史轮，留在首个过程事件的位置。
//
// 过程事件怎样找到自己那一轮：
//   - 带轮次标识（round_id）：与终稿的标识相同，精确归组。同一 agent 会并行跑多轮（执行者的几个
//     动作、评估者的几条验证），只凭先后顺序分不清；
//   - 不带（标识上线之前落库的）：归同一 agent 的下一条终稿。
//
// reasoning 行带 round（本次用户指令内的推理轮号，公开讨论和明确的只读问答都不打断轮次——一次指令=一个计数周期）。

export type RoundRow = { kind: 'round'; key: string; agent: string; process: Message[] }
type HistoricalRound = Omit<RoundRow, 'kind'> & { kind: 'history' }

export type ThreadRow =
  | { kind: 'divider'; key: string; label: string }
  | { kind: 'msg'; key: number; msg: Message; round?: number; process?: Message[] }
  | RoundRow
  | HistoricalRound

// dayKey/dayLabel 由调用方注入（避免 lib 循环依赖 format 的时间格式细节耦合到此纯逻辑）。
export interface ThreadRowDeps {
  dayKey: (iso: string) => string
  dayLabel: (iso: string) => string
}

const TERMINAL = new Set(['completed', 'aborted', 'failed'])

// 暂停、结束之前的工作不能因为任务继续而重新变成在途。带标识的迟到终稿仍能领走自己的过程；
// 旧记录没有标识，只能在同一段工作内按成员配对。
function endsWork(m: Message): boolean {
  const md = m.metadata
  return md?.kind === 'task_status' && (md.status === 'paused' || TERMINAL.has(md.status))
}

export function buildThreadRows(messages: Message[], deps: ThreadRowDeps, active = true): ThreadRow[] {
  const settled = new Map<number, ThreadRow>()
  let round = 0
  let boundary = 0
  const legacyKey = (m: Message) => `agent:${boundary}:${m.metadata?.agent_name ?? ''}`
  // 等终稿来领的过程事件
  const waiting = new Map<string, Message[]>()
  const finished = new Map<string, Extract<ThreadRow, { kind: 'msg' }>>()
  const collect = (key: string, m: Message) => {
    const process = waiting.get(key)
    if (process) process.push(m)
    else waiting.set(key, [m])
  }
  const take = (key: string): Message[] => {
    const got = waiting.get(key) ?? []
    waiting.delete(key)
    return got
  }

  for (const m of messages) {
    const tag = classifyMessage(m)
    if (isRoundProcess(tag)) {
      // 显式轮号优先于到达顺序：终稿之后才补写的过程仍属于那张卡。
      const roundId = m.metadata?.round_id
      const owner = roundId && finished.get(roundId)
      if (owner) (owner.process ??= []).push(m)
      else collect(roundId || legacyKey(m), m)
      continue
    }
    if (endsWork(m)) boundary = m.seq
    // 重置轮号的只有正式指令。自动识别的消息照判出来的结论算：被判成提问的不打断工作记录的轮次
    // （与卡片上标的「提问」一致）；没有结论的旧消息按用途算，问助手的不算。
    if (tag === 'user' && (m.metadata?.intent
      ? m.metadata.intent === 'action'
      : !m.metadata?.ask_only && !m.metadata?.mentions?.includes('assistant'))) round = 0
    let roundNo: number | undefined
    let process: Message[] | undefined
    if (tag === 'reasoning') {
      if (!isRespondRound(m)) {
        round += 1
        roundNo = round
      }
      // 终稿先领走不带标识、一直等它的那些，再领走与自己同一轮的
      const own = [...take(legacyKey(m)), ...take(m.metadata?.round_id ?? '')]
      if (own.length) process = own.sort((a, b) => a.seq - b.seq)
    }
    const row = { kind: 'msg' as const, key: m.seq, msg: m, round: roundNo, process }
    settled.set(m.seq, row)
    if (tag === 'reasoning' && m.metadata?.round_id) finished.set(m.metadata.round_id, row)
  }

  // 按首个过程事件归位，再插日期分隔，避免跨天的历史轮挂到次日。Map 的插入顺序就是各轮首现顺序。
  const pending: RoundRow[] = []
  for (const process of waiting.values()) {
    const first = process[0]
    const row = { key: roundKey(process), agent: first.metadata?.agent_name ?? '', process }
    if (active && first.seq > boundary && !isSuspended(process)) pending.push({ kind: 'round', ...row })
    else settled.set(first.seq, { kind: 'history', ...row })
  }
  const out: ThreadRow[] = []
  let lastDay = ''
  for (const m of messages) {
    const row = settled.get(m.seq)
    if (!row) continue
    const day = deps.dayKey(m.created_at)
    if (day && day !== lastDay) {
      out.push({ kind: 'divider', key: 'day-' + day, label: deps.dayLabel(m.created_at) })
      lastDay = day
    }
    out.push(row)
  }
  return out.concat(pending)
}

export function isSuspended(process: Message[]): boolean {
  return process.some((m) => m.metadata?.kind === 'tool_result' && m.metadata.suspended === true)
}

/** 一轮的标识：取自这一轮的过程事件本身，这一轮从「在途」变成「已出终稿」时不变——卡与展开状态跟着它走。 */
export function roundKey(process: Message[]): string {
  return 'round-' + (process[0]?.metadata?.round_id || process[0]?.seq)
}

/** 一轮里的一步：模型这一步写下的思考（没写就没有），与它为此调起的工具。 */
export interface StepGroup {
  /** 折叠组的标识：步的标识；没有步标识的过程事件（标识上线之前、循环之外执行的调用）共用一组 */
  key: string
  thought?: Message
  tools: Message[]
}

/**
 * 把一轮的过程按步分组，组按首个事件的先后排列：一步的思考在它的工具之前落库，组内思考在上、
 * 工具在下。没有步标识的过程事件归同一组——标识上线之前的轮只有这一组，照旧是一组工具调用。
 */
export function groupSteps(process: Message[]): StepGroup[] {
  const groups = new Map<string, StepGroup>()
  for (const m of process) {
    const id = m.metadata?.step_id
    const key = id ? 'step-' + id : roundKey(process)
    let g = groups.get(key)
    if (!g) {
      g = { key, tools: [] }
      groups.set(key, g)
    }
    if (classifyMessage(m) === 'step') g.thought = m
    else g.tools.push(m)
  }
  return [...groups.values()]
}

/**
 * 行的作者：reasoning 归产出它的智能体，成员在群里的发言归发言的成员，助手的回答归 assistant，
 * 坐实的发现归坐实它的评估者；其余（人的消息、任务状态、引导回执）没有作者。
 *
 * 只认这几种而不看一切过程事件：步与工具事件的归属在整理成行时已经归进各自的那一轮（见
 * buildThreadRows），不单独成行。
 */
export function authorOf(msg: Message): string {
  const tag = classifyMessage(msg)
  if (tag === 'reasoning' || tag === 'finding' || tag === 'speech') return msg.metadata?.agent_name || ''
  if (tag === 'assistant') return 'assistant'
  return ''
}

/**
 * 时间线的骨架：人的指令、任务的生命周期节点、运行中引导的回执、等人决定的审批、系统的提示。它们不属于
 * 任何一个智能体，按智能体筛选时留着——读某一个智能体的一段工作时，靠它们知道这些工作是在哪条
 * 指令之后、任务走到了哪一步；审批要人处理，筛掉了就会被漏看。
 */
export function isSkeleton(row: ThreadRow): boolean {
  if (row.kind !== 'msg') return false
  const tag = classifyMessage(row.msg)
  return tag === 'user' || tag === 'discussion' || tag === 'announcement' || tag === 'notice' || tag === 'unknown' ||
    tag === 'task-status' || tag === 'steering' || tag === 'approval'
}

export type ThreadView = 'all' | 'discussion' | 'work' | 'results'

// 先归轮、再筛选，切换视图不影响步骤归属或轮号。工作轮记录过程和产出，不冒充正式结果。
// 被点名之后的回应轮是群里的答问，只归讨论。
// 系统的提示哪个视图都留着：它是程序对某件事的交代（没能回答、没能写入、没人回应），切到哪个视图都该看得到。
function inView(row: Exclude<ThreadRow, { kind: 'divider' }>, view: ThreadView): boolean {
  if (view === 'all') return true
  if (row.kind !== 'msg') return view === 'work'
  const tag = classifyMessage(row.msg)
  if (tag === 'notice') return true
  if (view === 'results') return tag === 'finding' || (tag === 'task-status' && TERMINAL.has(row.msg.metadata!.status))
  const respond = isRespondRound(row.msg)
  if (view === 'discussion') {
    return tag === 'discussion' || tag === 'speech' || respond || tag === 'user' || tag === 'assistant' || tag === 'announcement'
  }
  return (tag === 'reasoning' && !respond) || tag === 'approval' || tag === 'task-status' || tag === 'steering'
}

/** 在当前视图内按智能体多选（保留骨架），移除后面再没有可见内容的日期分隔。 */
export function filterThreadRows(rows: ThreadRow[], agents: readonly string[], view: ThreadView = 'all'): ThreadRow[] {
  if (agents.length === 0 && view === 'all') return rows
  const selected = new Set(agents)
  const visible = rows.map((r) => {
    if (r.kind === 'divider') return true
    if (!inView(r, view)) return false
    return !selected.size || isSkeleton(r) || selected.has(r.kind === 'msg' ? authorOf(r.msg) : r.agent)
  })
  let contentFollows = false
  for (let i = rows.length - 1; i >= 0; i--) {
    if (rows[i].kind === 'divider') {
      visible[i] = contentFollows
      contentFollows = false
    } else if (visible[i]) {
      contentFollows = true
    }
  }
  return rows.filter((_, i) => visible[i])
}

export interface AgentActivity {
  name: string
  /** 这个智能体在时间线上的条目数：出过终稿的轮各一条（被点名之后的回应轮也算），没有终稿的轮也算，
   *  它在群里的发言、坐实的发现归它 */
  count: number
  /** 它调用了多少次工具：它各轮的工具调用之和（还没出终稿的轮也算） */
  toolCalls: number
}

/**
 * 时间线上出现过的智能体及其条目数、工具调用数（authorOf 的口径）：登记过的身份（与身份配色的
 * 登记顺序一致）在前，其余按首现排在后面。
 */
export function agentActivity(rows: ThreadRow[], live: readonly string[] = []): AgentActivity[] {
  const entries = new Map<string, AgentActivity>()
  const activityOf = (name: string): AgentActivity => {
    let a = entries.get(name)
    if (!a) {
      a = { name, count: 0, toolCalls: 0 }
      entries.set(name, a)
    }
    return a
  }
  for (const r of rows) {
    if (r.kind === 'divider') continue
    const name = r.kind === 'msg' ? authorOf(r.msg) : r.agent
    if (!name) continue
    const a = activityOf(name)
    a.count += 1
    if (r.process) a.toolCalls += r.process.filter((t) => t.metadata?.kind === 'tool_call').length
  }
  // 首条回答尚在流式输出时就能筛选；增量不另计一轮。
  for (const name of live) activityOf(name)
  // 不在登记表里的同为一个名次，稳定排序保持它们的首现顺序
  return [...entries.values()].sort((a, b) => knownRank(a.name) - knownRank(b.name))
}

function knownRank(name: string): number {
  const i = KNOWN_CALL_ROLES.indexOf(name)
  return i === -1 ? KNOWN_CALL_ROLES.length : i
}

// 调用与结果只配对一次，剩余调用只在其所属轮仍在途时显示为执行中。
//   - call_id 配对：按成员、轮、工具和调用编号精确匹配——并发同名工具
//     乱序完成（call1 call2 result2 result1）时 FIFO 会把 result2 配给 call1；
//   - FIFO 兜底：无调用编号的历史事件只在同一轮或工作段内按成员和工具配对；
//   - 带 call_id 但对不上号的 result 视为孤儿（其 call 事件已丢，FIFO 会
//     错拿别人的 call）。
export interface ToolPairs {
  matched: Map<number, Message> // call Seq → result 消息
  matchedResultSeqs: Set<number> // 已配对的 result Seq
  orphanResults: Message[] // 配不上 call 的孤立结果
  running: Set<number> // 已见 call 未见 result（执行中/悬挂）
}

export function pairToolResults(messages: Message[]): ToolPairs {
  const fifo = new Map<string, number[]>()
  const byCallId = new Map<string, number>()
  let boundary = 0
  const state: ToolPairs = {
    matched: new Map(),
    matchedResultSeqs: new Set(),
    orphanResults: [],
    running: new Set(),
  }
  for (const m of messages) {
    const ev = m.metadata
    if (endsWork(m)) {
      state.running.clear()
      fifo.clear()
      boundary = m.seq
    }
    if (!ev?.tool_name) continue
    const k = `${ev.agent_name}\u0000${ev.tool_name}\u0000${ev.round_id || `segment:${boundary}`}`
    const callKey = `${k}\u0000${ev.call_id}`
    if (ev.kind === 'tool_call') {
      if (ev.call_id) byCallId.set(callKey, m.seq)
      else {
        const q = fifo.get(k) ?? []
        q.push(m.seq)
        fifo.set(k, q)
      }
      state.running.add(m.seq)
    } else if (ev.kind === 'tool_result') {
      let callSeq: number | undefined
      if (ev.call_id) {
        callSeq = byCallId.get(callKey)
        if (callSeq !== undefined) byCallId.delete(callKey)
      } else {
        const q = fifo.get(k)
        if (q && q.length > 0) {
          callSeq = q.shift()
          fifo.set(k, q)
        }
      }
      if (callSeq !== undefined) {
        state.matched.set(callSeq, m)
        state.matchedResultSeqs.add(m.seq)
        state.running.delete(callSeq)
      } else {
        state.orphanResults.push(m)
      }
    }
  }
  return state
}
