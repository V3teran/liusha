import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Brain } from 'lucide-react'
import type { Message } from '@/api/types'
import { useConversationStore } from '@/stores/conversation'
import { dayKey, dayLabel } from '@/lib/format'
import {
  agentActivity,
  authorOf,
  buildThreadRows,
  filterByAgent,
  inFlightToolCalls,
  pairToolResults,
  placeRounds,
} from './threadRows'
import { classifyMessage } from './messageKind'
import { useTypewriter } from '@/hooks/useTypewriter'
import { useCopyToClipboard } from '@/hooks/useCopyToClipboard'
import { AgentCard } from './AgentCard'
import { AgentFilter } from './AgentFilter'
import { RoundSteps } from './RoundSteps'
import { useExpansion } from './useExpansion'
import { CommandBlock } from './cards/CommandBlock'
import { CardHeader } from './cards/CardHeader'
import { Markdown } from './cards/Markdown'
import { LiveText, RoundConclusion, RoundHeader } from './cards/Round'
import { Fold, OpenFold } from './Fold'
import { FindingCard } from './cards/FindingCard'
import { TaskStatusCard } from './cards/TaskStatusCard'
import { SteeringCard } from './cards/SteeringCard'
import { ApprovalCard } from './cards/ApprovalCard'

const ROW_DEPS = { dayKey, dayLabel }

/** 卡上「复制」复制的正文：一轮的结论、聊天的回答；别的卡没有可复制的正文。 */
function cardCopyText(r: { msg: Message }): string | undefined {
  const tag = classifyMessage(r.msg)
  if (tag === 'reasoning') return r.msg.metadata?.text || r.msg.content
  if (tag === 'assistant') return r.msg.content
  return undefined
}

/**
 * 对话的执行轨迹：消息流整理成「行」后自上而下渲染。一个智能体的一轮是一张卡——身份、一步一步的
 * 过程（每步先是思考、再是为此调起的工具）、结论——已出终稿的轮按终稿先后排列。终稿还没到的轮
 * 同样一轮一张卡（卡里只有已落定的各步），放在最后，出终稿后挪到它在消息流里的位置：在途时就并进同一智能体的一张卡、
 * 出了终稿再拆开，几轮并行时先合后分，对不上「一轮一张卡」。流式思考按智能体合道，分不清
 * 属于哪一轮，单独成卡排在它们之后。
 *
 * 任务在跑的信号在顶栏（状态与逐秒走的耗时），轨迹里不另放「工作中」的指示。
 */

/** 排在最后、还没有终稿的卡：在途的一轮，或一个智能体的流式思考道。 */
type PendingCard =
  | { kind: 'round'; key: string; agent: string; process: Message[] }
  | { kind: 'stream'; agent: string }
export function TimelineThread({
  active,
  agents,
  onAgentsChange,
}: {
  active?: boolean
  /** 选中的智能体（筛选）；空 = 全部 */
  agents: string[]
  onAgentsChange: (names: string[]) => void
}) {
  const messages = useConversationStore((s) => s.messages)
  const liveStreams = useConversationStore((s) => s.liveStreams)
  const liveOrder = useConversationStore((s) => s.liveOrder)
  const awaitingReply = useConversationStore((s) => s.awaitingReply)
  const expansion = useExpansion()
  const elRef = useRef<HTMLDivElement>(null)
  const [atBottom, setAtBottom] = useState(true)
  const [unread, setUnread] = useState(0)
  const prevLenRef = useRef(0)
  const { copiedKey, copy } = useCopyToClipboard()

  // 派生值 memo 化：本组件订阅 liveStreams，SSE 每帧 delta 都会重渲染——
  // 全量消息推导（行整理/在途工具/结果配对）不缓存的话每帧 O(N) 重算 + 下游卡片全量重渲染。
  const rows = useMemo(() => buildThreadRows(messages, ROW_DEPS), [messages])
  const runningTools = useMemo(() => (active ? inFlightToolCalls(messages) : undefined), [active, messages])
  const toolPairs = useMemo(() => pairToolResults(messages), [messages])
  const activity = useMemo(() => agentActivity(rows), [rows])

  // 筛选只认这个对话里出现过的智能体：带着筛选切换到没有它们的对话时，不生效
  const selected = useMemo(() => {
    const present = new Set(activity.map((a) => a.name))
    return agents.filter((name) => present.has(name))
  }, [agents, activity])

  // 按消息流排的行。任务在跑时，终稿还没到的轮是正在做的事，排在最后（见 pending）；任务结束后
  // 它们再也等不到终稿，回到自己发生的位置
  const settled = useMemo(() => {
    const visible = filterByAgent(rows, selected)
    return active ? visible.filter((r) => r.kind !== 'round') : placeRounds(visible)
  }, [rows, selected, active])
  // 在途的轮一轮一张卡，按首个过程事件的先后；流式思考道跟在它们后面
  const pending = useMemo(() => {
    const cards: PendingCard[] = []
    for (const r of active ? rows : []) {
      if (r.kind === 'round' && (selected.length === 0 || selected.includes(r.agent))) {
        cards.push({ kind: 'round', key: r.key, agent: r.agent, process: r.process })
      }
    }
    for (const lane of liveOrder) {
      if (selected.length === 0 || selected.includes(lane)) cards.push({ kind: 'stream', agent: lane })
    }
    return cards
  }, [rows, liveOrder, selected, active])
  const activityCount = settled.filter((r) => r.kind !== 'divider').length + pending.length

  const nearBottom = useCallback(() => {
    const e = elRef.current
    if (!e) return true
    return e.scrollHeight - e.scrollTop - e.clientHeight < 120
  }, [])

  const stickToBottom = useCallback(() => {
    const stick = nearBottom()
    requestAnimationFrame(() => {
      if (stick && elRef.current) elRef.current.scrollTop = elRef.current.scrollHeight
    })
  }, [nearBottom])

  const onScroll = useCallback(() => {
    setAtBottom((wasBottom) => {
      const isBottom = nearBottom()
      if (isBottom && !wasBottom) setUnread(0)
      return isBottom
    })
  }, [nearBottom])

  const scrollToBottom = useCallback(() => {
    if (elRef.current) elRef.current.scrollTop = elRef.current.scrollHeight
    setUnread(0)
  }, [])

  useEffect(() => {
    const n = activityCount
    const prev = prevLenRef.current
    // 会话首绘（切入会话、历史批次落地）：无条件滚到最低——打开对话就该看最新，
    // 不能依赖 nearBottom（长历史从顶部渲染时永不接近底部，粘底逻辑不会触发）。
    const firstPaint = prev === 0 && n > 0
    if (firstPaint) {
      requestAnimationFrame(() => {
        if (elRef.current) elRef.current.scrollTop = elRef.current.scrollHeight
      })
      setAtBottom(true)
      setUnread(0)
    } else if (nearBottom()) {
      stickToBottom()
    } else if (n > prev) {
      setUnread((u) => u + (n - prev))
    }
    prevLenRef.current = n
  }, [activityCount, nearBottom, stickToBottom])

  useEffect(() => {
    stickToBottom()
  }, [liveOrder, liveStreams, active, stickToBottom])

  // 没有终稿的一轮：在途（任务在跑）或没等到结论就结束了（任务已结束）。身份行写明它走到哪了
  const renderRound = (key: string, agent: string, process: Message[]) => (
    <AgentCard key={key} agentName={agent}>
      <RoundHeader agentName={agent} phase={active ? 'live' : 'unconcluded'} />
      <RoundSteps process={process} expansion={expansion} runningSeqs={runningTools} pairs={toolPairs} ended={!active} />
    </AgentCard>
  )

  return (
    <div className="relative flex min-h-0 flex-1 flex-col">
      {activity.length > 0 && <AgentFilter agents={activity} value={selected} onChange={onAgentsChange} />}

      <div ref={elRef} className="flex-1 overflow-y-auto py-4 pl-2 pr-4" role="region" aria-label="执行轨迹" onScroll={onScroll}>
        {/* 播报区只放落定的行：新落定一行读屏播报一次。还在长的（推理中的轮、流式的那一道）放在区外——
            打字机每一帧都重写正文，放在区内会被当成源源不断的新增内容刷屏 */}
        <div role="log" aria-live="polite" aria-relevant="additions" aria-label="执行记录">
          {settled.map((r) => {
            if (r.kind === 'round') return renderRound(r.key, r.agent, r.process)
            if (r.kind === 'divider') {
              return (
                <div key={r.key} className="ml-10 my-2.5 flex items-center gap-3 text-xs text-text-secondary">
                  <span className="h-px flex-1 bg-border" />
                  <span className="flex-shrink-0 font-mono">{r.label}</span>
                  <span className="h-px flex-1 bg-border" />
                </div>
              )
            }
            const tag = classifyMessage(r.msg)
            if (tag === 'user') {
              return (
                <CommandBlock
                  key={r.key}
                  content={r.msg.content}
                  createdAt={r.msg.created_at}
                  attachments={r.msg.metadata?.attachments}
                  copied={copiedKey === String(r.msg.seq)}
                  onCopy={() => copy(String(r.msg.seq), r.msg.content)}
                />
              )
            }
            if (tag === 'task-status') {
              // 任务生命周期节点 → 居中系统窄条（系统判定无归属）
              return <TaskStatusCard key={r.key} md={r.msg.metadata!} />
            }
            if (tag === 'steering') {
              // 运行中引导的回执 → 同为居中系统窄条（人的操作，不归属任何 agent）
              return <SteeringCard key={r.key} msg={r.msg} />
            }
            if (tag === 'approval') {
              // 要人批准的审批（执行者或评估者要做的调用比中审批规则被拦下）→ 系统节点，就地可批准 / 驳回（状态按审批 ID 现取）
              return <ApprovalCard key={r.key} msg={r.msg} />
            }
            if (tag === 'finding') {
              // 坐实的发现 → 系统节点，按严重度着色。它带着评估者的 agent_name 只因为经评估者坐实：
              // 套上 agent 卡会顶着一个「评估」的头像，看起来像评估者的发言
              return (
                <div key={r.key} className="max-w-4xl pb-6 pl-10">
                  <FindingCard
                    summary={typeof r.msg.metadata?.summary === 'string' ? r.msg.metadata.summary : ''}
                    severity={typeof r.msg.metadata?.severity === 'string' ? r.msg.metadata.severity : 'info'}
                    host={typeof r.msg.metadata?.host === 'string' ? r.msg.metadata.host : undefined}
                    target={typeof r.msg.metadata?.target === 'string' ? r.msg.metadata.target : undefined}
                  />
                </div>
              )
            }
            // 聊天回答与任务 agent 的结论同一张卡：头像色环标识身份 + 卡内折叠思考 + 正文
            const name = authorOf(r.msg)
            const copyText = cardCopyText(r)
            return (
              <AgentCard
                key={r.key}
                agentName={name}
                createdAt={r.msg.created_at}
                copied={copiedKey === String(r.msg.seq)}
                onCopy={copyText ? () => copy(String(r.msg.seq), copyText) : undefined}
              >
                {tag === 'assistant' ? (
                  // 聊天回答与一轮同构：身份 → 内部思考（折叠）→ 正文
                  <>
                    <CardHeader agentName={name} activity="答复" />
                    <div className="mt-2.5 flex flex-col gap-1.5">
                      {typeof r.msg.metadata?.thinking === 'string' && r.msg.metadata.thinking.trim() !== '' && (
                        <Fold
                          icon={Brain}
                          label="内部思考"
                          text={r.msg.metadata.thinking}
                          foldKey={`msg-${r.msg.seq}:thinking`}
                          expansion={expansion}
                        />
                      )}
                      <Markdown content={r.msg.content} className="text-text" />
                    </div>
                  </>
                ) : (
                  // 一轮由外到内：身份 → 一步一步（想了什么 → 为此调了哪些工具）→ 得出什么
                  <>
                    <RoundHeader
                      agentName={name}
                      round={r.round}
                      inTokens={r.msg.metadata?.in_tokens}
                      outTokens={r.msg.metadata?.out_tokens}
                      latencyMs={r.msg.metadata?.latency_ms}
                    />
                    <RoundSteps
                      process={r.process ?? []}
                      expansion={expansion}
                      runningSeqs={runningTools}
                      pairs={toolPairs}
                      ended={!active}
                      conclusion={
                        <RoundConclusion
                          text={r.msg.metadata?.text || r.msg.content}
                          thinking={r.msg.metadata?.thinking}
                          foldKey={`msg-${r.msg.seq}`}
                          expansion={expansion}
                        />
                      }
                    />
                  </>
                )}
              </AgentCard>
            )
          })}
        </div>

        {/* 指令发出、还没有任何回应：谁来回应此刻还不知道（聊天回答或下发成任务），不带头像，
            只占住回应将出现的位置（与智能体卡的气泡同一左缘、同一个样子） */}
        {awaitingReply && (
          <div className="pb-6 pl-10" role="status" aria-live="polite" data-thinking-node>
            <div className="inline-flex items-center gap-2.5 rounded-xl rounded-tl-md bg-surface px-4 py-3">
              <span className="flex items-center gap-1" aria-hidden>
                <span className="h-1.5 w-1.5 rounded-full bg-text-tertiary motion-safe:animate-pulse [animation-delay:0ms]" />
                <span className="h-1.5 w-1.5 rounded-full bg-text-tertiary motion-safe:animate-pulse [animation-delay:160ms]" />
                <span className="h-1.5 w-1.5 rounded-full bg-text-tertiary motion-safe:animate-pulse [animation-delay:320ms]" />
              </span>
              <span className="text-sm text-text-secondary">正在思考…</span>
            </div>
          </div>
        )}

        {/* 推理中的轮与流式思考道是用户可见的正文（Markdown 里的 URL 是可聚焦链接），不对读屏隐藏；
            它们在播报区之外，逐字增量不会被播报，读屏按需浏览即可。 */}
        {pending.map((c) =>
          c.kind === 'round' ? (
            renderRound(c.key, c.agent, c.process)
          ) : (
            <div key={`live-${c.agent}`} data-live-node>
              <AgentCard agentName={c.agent}>
                <LiveLane agentName={c.agent} lane={liveStreams[c.agent]} />
              </AgentCard>
            </div>
          ),
        )}
      </div>

      {!atBottom && (
        <button
          type="button"
          onClick={scrollToBottom}
          className="absolute inset-x-0 bottom-4 z-10 mx-auto flex w-fit items-center gap-1.5 rounded-full bg-accent-soft px-4 py-1.5 text-sm font-medium text-accent shadow-lg hover:bg-accent/10 hover:text-accent-hover"
        >
          <span>{unread > 0 ? `${unread > 99 ? '99+' : unread} 条新动态` : '回到最新'}</span>
          <span className="text-sm leading-none">↓</span>
        </button>
      )}
    </div>
  )
}

/** 正在流式写的内部思考：开着的折叠，写完落定后换成收起的那一个。 */
function LiveThinking({ text }: { text: string }) {
  const typed = useTypewriter(text)
  return <OpenFold icon={Brain} label="内部思考" status="思考中…" text={typed} />
}

/**
 * 智能体正在流式输出的这一步：身份行在最前，其后是还在写的内部思考，再是还在写的正文——与落定的
 * 卡同一个骨架、同一套间距，落定时只是换成收起的折叠与定稿的正文。
 */
function LiveLane({
  agentName,
  lane,
}: {
  agentName: string
  lane: { thinking: string; text: string }
}) {
  const typed = useTypewriter(lane.text)
  return (
    <>
      {agentName === 'assistant' ? (
        <CardHeader agentName={agentName} activity="答复" />
      ) : (
        <RoundHeader agentName={agentName} phase="live" />
      )}
      <div className="mt-2.5 flex flex-col gap-1.5">
        {lane.thinking.trim() !== '' && <LiveThinking text={lane.thinking} />}
        <LiveText text={typed} agentName={agentName} />
      </div>
    </>
  )
}
