import { create } from 'zustand'
import type { Message } from '@/api/types'

// LaneBuffers 是单个 agent 活动道的双通道缓冲：thinking（模型内部 CoT，折叠区
// 流式展示）与 text（ReAct thought 正文，打字机）。终态消息到达即整道清空。
interface LaneBuffers {
  thinking: string
  text: string
}

interface ConversationState {
  messages: Message[]
  seqSet: Set<number>
  withdrawn: Set<number>
  lastSeq: number
  // 流式活动气泡：按成员和轮次分道（认知循环四 agent 并发思考 + 助手）。
  // liveStreams 是 agent → 双通道缓冲；liveOrder 记录首现序（渲染保序）。
  // 道 = agent_name + round_id（助手为 assistant），落定的消息到达即清对应道：
  // agent 推理道由它落定的一步（kind=step）或一轮终稿（kind=reasoning）清、助手的那一道由 assistant 完整消息清。
  liveStreams: Record<string, LaneBuffers>
  liveOrder: string[]
  // 「正在思考」占位：用户消息发出 → 首个 AI 信号（增量帧或 assistant 消息落地）
  // 之间的空窗指示。空窗 = 异步意图分类 + 首 token 延迟（可达十几秒），
  // 无占位则用户无从区分「在干活」与「挂了」。
  awaitingReply: boolean
  awaitingConversation?: string
  beginAwaitingReply(conversationId?: string): void
  ingest(m: Message): void
  ingestHistory(conversationId: string, batch: readonly Message[]): void
  appendLiveDelta(chunk: string, agentName?: string, channel?: 'thinking' | 'text', roundId?: string): void
  disconnect(): void
  reset(conversationId?: string): void
}

// 落定的消息清哪条道：agent 落定的一步（metadata.kind=step）或一轮终稿（kind=reasoning）清该 agent
// 的道——那一步流式过的内容已作为这条消息落库，换由它在轮卡里呈现；助手完整回复（role=assistant
// 的普通消息）清 assistant 道。
// 任务生命周期终态节点（task_status 的 completed/aborted/failed）清全部道——
// 任务已结束，一切流式活动随之收场（停止后四 agent 的打字气泡不得残留；
// 正常收敛时各道已被自己的终态清过，此处幂等兜底）。
function laneKey(agent: string, roundId?: string) {
  return roundId ? `${agent}:${roundId}` : agent
}

export function laneAuthor(lane: string) {
  const colon = lane.indexOf(':')
  return colon === -1 ? lane : lane.slice(0, colon)
}

function clearedLane(m: Message): string | undefined {
  if (m.metadata?.kind === 'reasoning' || m.metadata?.kind === 'step') return m.metadata.agent_name ? laneKey(m.metadata.agent_name, m.metadata.round_id) : undefined
  if (m.kind === 'message' && m.role === 'assistant') return 'assistant'
  return undefined
}

// isTaskFinalStatus 报告消息是否为任务生命周期终态节点（清全部道的信号）。
function isTaskFinalStatus(m: Message): boolean {
  if (m.metadata?.kind !== 'task_status') return false
  return ['completed', 'aborted', 'failed'].includes(m.metadata.status ?? '')
}

function dropLane(streams: Record<string, LaneBuffers>, order: string[], lane: string) {
  const next = { ...streams }
  delete next[lane]
  return { liveStreams: next, liveOrder: order.filter((k) => k !== lane) }
}

function withoutText(m: Message): Message {
  if (m.metadata?.kind !== 'discussion') return m
  return { ...m, content: '', metadata: { ...m.metadata, withdrawn: true, mentions: [] } }
}

// 按 seq 有序去重持有当前会话的消息。SSE 补历史 + 实时可能重叠，靠 seq 去重。
export const useConversationStore = create<ConversationState>((set, get) => ({
  messages: [],
  seqSet: new Set<number>(),
  withdrawn: new Set<number>(),
  lastSeq: 0,
  liveStreams: {},
  liveOrder: [],
  awaitingReply: false,

  // beginAwaitingReply 在用户消息发出时置位（Composer 发送成功即调）；由首个 AI 信号
  // 清除——appendLiveDelta 的任何增量（助手回答的打字机 or agent 思考道）或 ingest
  // 落地的 assistant 消息（回答终稿 / reasoning 终态 / 提示消息 / 扫描派发事件）。
  // 用户自己消息的 ingest（补拉）不清除。
  beginAwaitingReply(conversationId) {
    set({ awaitingReply: true, awaitingConversation: conversationId })
  },

  // 首屏一次提交。正文先按撤回名单清理，再交给组件，避免大批量回放时逐条复制整个历史。
  ingestHistory(conversationId, batch) {
    const state = get()
    if (state.messages.length || state.seqSet.size || state.liveOrder.length) {
      // 首屏请求在途时可能已经收到当前会话的发布回执。
      for (const m of batch) if (m.conversation_id === conversationId) state.ingest(m)
      return
    }
    const seqSet = new Set<number>()
    const withdrawn = new Set<number>()
    const visible: Message[] = []
    let lastSeq = 0
    let awaitingReply = state.awaitingReply
    for (const m of batch) {
      if (m.conversation_id !== conversationId) continue
      const meta = m.metadata
      if (meta?.kind === 'withdrawal' && meta.target_seq) withdrawn.add(meta.target_seq)
      if (meta?.kind === 'discussion' && meta.withdrawn === true) withdrawn.add(m.seq)
      if (seqSet.has(m.seq)) continue
      seqSet.add(m.seq)
      lastSeq = Math.max(lastSeq, m.seq)
      if (meta?.kind === 'withdrawal') continue
      visible.push(m)
      if (m.role === 'assistant' && meta?.kind !== 'announcement') awaitingReply = false
    }
    visible.sort((a, b) => a.seq - b.seq)
    set({ seqSet, withdrawn, lastSeq, awaitingReply,
      messages: visible.map((m) => withdrawn.has(m.seq) ? withoutText(m) : m),
    })
  },

  ingest(m: Message) {
    const { seqSet, messages, liveStreams, liveOrder, awaitingReply, lastSeq, withdrawn } = get()
    // HTTP 回执可能先清空原文；之后到达的撤回通知有自己的序号，仍须推进历史进度。
    const removal = m.metadata?.kind === 'withdrawal'
    const target = removal ? m.metadata?.target_seq :
      m.metadata?.kind === 'discussion' && m.metadata.withdrawn === true ? m.seq : undefined
    const duplicate = seqSet.has(m.seq)
    const redact = !!target && !withdrawn.has(target)
    if (duplicate && !redact) {
      // 同一条消息的更新只有两种，后到的版本替换原消息：求答的处境（等待回应 → 已回应 / 无人回应 / 已中断）、
      // 自动识别的结论（消息先上时间线，判出来是提问还是指令之后再更新）
      const at = messages.findIndex((v) => v.seq === m.seq)
      if (at !== -1 && (m.metadata?.ask || m.metadata?.intent) && JSON.stringify(messages[at].metadata) !== JSON.stringify(m.metadata)) {
        const updated = messages.slice()
        updated[at] = m
        set({ messages: updated })
      }
      return
    }
    const progress = {
      seqSet: duplicate ? seqSet : new Set(seqSet).add(m.seq),
      lastSeq: Math.max(lastSeq, m.seq),
      withdrawn: redact ? new Set(withdrawn).add(target) : withdrawn,
    }
    if (duplicate || removal) {
      set({ ...progress, messages: redact ? messages.map((v) => v.seq === target ? withoutText(v) : v) : messages })
      return
    }
    if (progress.withdrawn.has(m.seq)) m = withoutText(m)

    // 二分查找插入位置以保持升序。
    // 事件多数尾部追加，但补历史可能乱序到达。
    let lo = 0
    let hi = messages.length
    while (lo < hi) {
      const mid = (lo + hi) >> 1
      if (messages[mid].seq < m.seq) {
        lo = mid + 1
      } else {
        hi = mid
      }
    }
    const nextMessages = messages.slice()
    nextMessages.splice(lo, 0, m)

    const lane = clearedLane(m)
    const lanes = isTaskFinalStatus(m)
      ? { liveStreams: {} as Record<string, LaneBuffers>, liveOrder: [] as string[] }
      : lane
        ? dropLane(liveStreams, liveOrder, lane)
        : { liveStreams, liveOrder }

    set({
      messages: nextMessages,
      ...progress,
      // 公告由系统写入，不能把它当成对用户提问的答复。
      awaitingReply: awaitingReply && (m.role === 'user' || m.metadata?.kind === 'announcement'),
      ...lanes,
    })
  },

  // appendLiveDelta 累积一段增量到该 agent 的道的对应通道（channel ∈
  // {thinking, text}，缺省 text；无 agent_name 归 assistant）。thinking 通道驱动
  // 折叠思考区流式、text 通道驱动打字机；新道进 liveOrder 尾部。
  appendLiveDelta(chunk: string, agentName?: string, channel?: 'thinking' | 'text', roundId?: string) {
    if (!chunk) return
    const lane = laneKey(agentName?.trim() || 'assistant', roundId)
    const ch: keyof LaneBuffers = channel === 'thinking' ? 'thinking' : 'text'
    set((state) => {
      const existed = lane in state.liveStreams
      const buf = state.liveStreams[lane] || { thinking: '', text: '' }
      return {
        liveStreams: { ...state.liveStreams, [lane]: { ...buf, [ch]: buf[ch] + chunk } },
        liveOrder: existed ? state.liveOrder : [...state.liveOrder, lane],
        // 首个增量到达：活动气泡本体已是「在干活」的证明，占位退场。
        awaitingReply: false,
      }
    })
  },

  disconnect() {
    // 增量帧无历史可补，不能把断线前后两段残文拼在一起。
    set({ liveStreams: {}, liveOrder: [], awaitingReply: false })
  },

  reset(conversationId) {
    const waiting = get().awaitingReply && get().awaitingConversation === conversationId
    set({
      messages: [],
      seqSet: new Set<number>(),
      withdrawn: new Set<number>(),
      lastSeq: 0,
      liveStreams: {},
      liveOrder: [],
      // 新建会话首次打开要保留等待提示，但不可把它带给别的会话。
      awaitingReply: waiting,
      awaitingConversation: waiting ? conversationId : undefined,
    })
  },
}))
