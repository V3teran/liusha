import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { ArrowDown, Brain, Info, Megaphone } from 'lucide-react'
import type { Message } from '@/api/types'
import { useAuthStore } from '@/stores/auth'
import { DiscussionTopic, TopicButton, topicIndex } from '@/features/workgroup/DiscussionTopic'
import { useWorkgroupOwner, useWorkgroupRoster } from '@/features/workgroup/useWorkgroup'
import { RoundSubjectChip } from '@/features/workgroup/WorkItemRefs'
import { laneAuthor, useConversationStore } from '@/stores/conversation'
import { dayKey, dayLabel } from '@/lib/format'
import {
  agentActivity,
  authorOf,
  buildThreadRows,
  filterByAgent,
  inFlightToolCalls,
  pairToolResults,
  placeRounds,
  type ThreadView,
} from './threadRows'
import { classifyMessage, isRespondRound } from './messageKind'
import { anchorSeq, authorLabel, isMessageAnchor, linkCitations } from './citations'
import { useTypewriter } from '@/hooks/useTypewriter'
import { useCopyToClipboard } from '@/hooks/useCopyToClipboard'
import { AgentCard } from './AgentCard'
import { AgentFilter } from './AgentFilter'
import { RoundSteps } from './RoundSteps'
import { useExpansion } from './useExpansion'
import { CommandBlock, OriginalLink, ReplyButton } from './cards/CommandBlock'
import { CardHeader } from './cards/CardHeader'
import { Markdown } from './cards/Markdown'
import { LiveText, RoundConclusion, RoundHeader } from './cards/Round'
import { Fold, OpenFold } from './Fold'
import { FindingCard } from './cards/FindingCard'
import { TaskStatusCard } from './cards/TaskStatusCard'
import { SteeringCard } from './cards/SteeringCard'
import { SpeechCard } from './cards/SpeechCard'
import { ApprovalCard } from './cards/ApprovalCard'
import { AnswerModelChip } from './AssistantModelSelect'

const ROW_DEPS = { dayKey, dayLabel }

// 系统落下的记录：居中的一条，不带成员头像——它不属于任何一个成员，不冒充谁的发言。
const SYSTEM_CARDS = {
  announcement: { icon: Megaphone, label: '系统通知' },
  notice: { icon: Info, label: '提示' },
  unknown: { icon: undefined, label: '未知事件' },
} as const

function SystemCard({ tag, text }: { tag: keyof typeof SYSTEM_CARDS; text: string }) {
  const { icon: Icon, label } = SYSTEM_CARDS[tag]
  return (
    <div data-card={tag} className="flex justify-center py-1.5">
      <div className="max-w-[85%] rounded-xl bg-surface-2 px-4 py-1.5 text-xs text-text-secondary">
        <div className="flex items-center justify-center gap-1.5 font-medium">
          {Icon && <Icon className="h-3.5 w-3.5" aria-hidden />}
          {label}
        </div>
        {text && <p className="mt-1 whitespace-pre-wrap break-words">{text}</p>}
      </div>
    </div>
  )
}

/** 卡上「复制」复制的正文：一轮的结论、助手的回答；别的卡没有可复制的正文。 */
function cardCopyText(r: { msg: Message }): string | undefined {
  const tag = classifyMessage(r.msg)
  if (tag === 'reasoning') return r.msg.metadata?.text || r.msg.content
  if (tag === 'assistant' || tag === 'speech') return r.msg.content
  return undefined
}

/**
 * 对话的执行轨迹：消息流整理成「行」后自上而下渲染。一个智能体的一轮是一张卡——身份、一步一步的
 * 过程（每步先是思考、再是为此调起的工具）、结论——已出终稿的轮按终稿先后排列。终稿还没到的轮
 * 同样一轮一张卡（卡里只有已落定的各步），放在最后，出终稿后挪到它在消息流里的位置：在途时就并进同一智能体的一张卡、
 * 出了终稿再拆开，几轮并行时先合后分，对不上「一轮一张卡」。流式增量按成员和轮次分道，单独成卡排在它们之后。
 *
 * 任务在跑的信号在顶栏（状态与逐秒走的耗时），轨迹里不另放「工作中」的指示。
 */

/** 排在最后、还没有终稿的卡：在途的一轮，或一个智能体的流式思考道。 */
type PendingCard =
  | { kind: 'round'; key: string; agent: string; process: Message[] }
  | { kind: 'stream'; agent: string; lane: string }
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
  // 不订阅流式增量（liveStreams）：模型逐令牌推送时每秒上百个增量，整条时间线跟着重渲染一遍的话
  // 长会话里主线程就被占满了（实测 90 行的时间线每个增量 25 毫秒以上）。正在写的那张卡自己订阅
  // 自己的那一道（见 LiveLaneCard）；这里只在有道开始或结束时跟着 liveOrder 变。
  const liveOrder = useConversationStore((s) => s.liveOrder)
  const awaitingReply = useConversationStore((s) => s.awaitingReply)
  const conversationId = messages[0]?.conversation_id
  const username = useAuthStore((s) => s.username)
  const owner = useWorkgroupOwner(conversationId)
  const roster = useWorkgroupRoster(conversationId)
  const names = useMemo(() => new Map<string, string>(roster.map((m) => [m.code, m.name])), [roster])
  const [view, setView] = useState<ThreadView>('all')
  const expansion = useExpansion()
  const elRef = useRef<HTMLDivElement>(null)
  const [atBottom, setAtBottom] = useState(true)
  const [unread, setUnread] = useState(0)
  const prevLenRef = useRef(0)
  const { copiedKey, copy } = useCopyToClipboard()

  // 派生值 memo 化：每来一条消息（运行中的任务一步一条）本组件都会重渲染——
  // 全量消息推导（行整理/在途工具/结果配对）不缓存的话每次 O(N) 重算。
  const rows = useMemo(() => buildThreadRows(messages, ROW_DEPS), [messages])
  const runningTools = useMemo(() => (active ? inFlightToolCalls(messages) : undefined), [active, messages])
  const toolPairs = useMemo(() => pairToolResults(messages), [messages])
  const activity = useMemo(() => {
    const items = agentActivity(rows, liveOrder.map(laneAuthor))
    // 从成员列表筛选尚未发言的成员时仍显示选中项，不能退回到全部消息。
    for (const code of agents) {
      if ((names.has(code) || code === 'assistant') && !items.some((a) => a.name === code)) {
        items.push({ name: code, count: 0, toolCalls: 0 })
      }
    }
    return items
  }, [rows, liveOrder, agents, names])
  const bySeq = useMemo(() => new Map(messages.map((msg) => [msg.seq, msg])), [messages])
  // 助手标注的出处只认本会话里还找得到的消息；找不到的标注原样留着，不编一个出处
  const citationAuthor = useCallback(
    (seq: number) => (bySeq.has(seq) ? authorLabel(bySeq.get(seq)!, names, username) : undefined),
    [bySeq, names, username],
  )

  const topics = useMemo(() => topicIndex(messages), [messages])
  const [topicSeq, setTopicSeq] = useState<number | null>(null)
  const topic = topicSeq === null ? undefined : topics.threads.get(topics.roots.get(topicSeq) ?? topicSeq)
  function topicButton(seq: number) {
    const thread = topics.threads.get(topics.roots.get(seq) ?? seq)
    if (!thread) return null
    return <TopicButton count={thread.length - 1} onOpen={() => setTopicSeq(seq)} />
  }
  // 回应与讨论里的回答卡上回到原消息的入口
  const originLink = (seq: number) => (
    <OriginalLink original={bySeq.get(seq)} username={username} names={names} onJump={jumpTo} />
  )

  // 忽略无效的成员筛选参数。
  const selected = useMemo(() => {
    const present = new Set(activity.map((a) => a.name))
    return agents.filter((name) => present.has(name))
  }, [agents, activity])

  // 按消息流排的行。任务在跑时，终稿还没到的轮是正在做的事，排在最后（见 pending）；任务结束后
  // 它们再也等不到终稿，回到自己发生的位置
  const settled = useMemo(() => {
    const visible = filterByAgent(rows, selected, view)
    return active ? visible.filter((r) => r.kind !== 'round') : placeRounds(visible)
  }, [rows, selected, active, view])
  // 在途的轮一轮一张卡，按首个过程事件的先后；流式思考道跟在它们后面
  const pending = useMemo(() => {
    const cards: PendingCard[] = []
    if (view === 'conclusions') return cards
    for (const r of active && view !== 'discussion' ? rows : []) {
      if (r.kind === 'round' && (selected.length === 0 || selected.includes(r.agent))) {
        cards.push({ kind: 'round', key: r.key, agent: r.agent, process: r.process })
      }
    }
    for (const lane of liveOrder) {
      const agent = laneAuthor(lane)
      if (view === 'discussion' && agent !== 'assistant') continue
      if (view === 'work' && agent === 'assistant') continue
      if (selected.length === 0 || selected.includes(agent)) cards.push({ kind: 'stream', agent, lane })
    }
    return cards
  }, [rows, liveOrder, selected, active, view])
  const activityCount = settled.filter((r) => r.kind !== 'divider').length + pending.length

  const showAwaiting = awaitingReply && (view === 'all' || view === 'discussion')
  const filterKey = JSON.stringify([conversationId, view, ...selected])
  const prevFilter = useRef(filterKey)
  const [jump, setJump] = useState<number | null>(null)
  const bottomFrame = useRef<number | undefined>(undefined)

  function jumpTo(seq: number) {
    // 原消息可能被视图或身份筛选隐藏，先让它回到列表，再定位。
    if (!elRef.current?.querySelector(`[data-message-seq="${seq}"]`)) {
      setView('all')
      if (selected.length) onAgentsChange([])
    }
    setJump(seq)
  }

  const nearBottom = useCallback(() => {
    const e = elRef.current
    if (!e) return true
    return e.scrollHeight - e.scrollTop - e.clientHeight < 120
  }, [])

  const stickToBottom = useCallback(() => {
    cancelAnimationFrame(bottomFrame.current ?? 0)
    bottomFrame.current = requestAnimationFrame(() => {
      if (elRef.current) elRef.current.scrollTop = elRef.current.scrollHeight
    })
  }, [])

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
    const prev = prevFilter.current === filterKey ? prevLenRef.current : 0
    prevFilter.current = filterKey
    prevLenRef.current = n
    if (jump !== null) {
      cancelAnimationFrame(bottomFrame.current ?? 0)
      const target = elRef.current?.querySelector<HTMLElement>(`[data-message-seq="${jump}"]`)
      if (!target && selected.length) return // 路由里的 ?agent= 还未清掉
      target?.focus({ preventScroll: true })
      target?.scrollIntoView?.({ block: 'center' })
      setJump(null)
      setUnread(0)
      return
    }
    // 会话首绘（切入会话、历史批次落地）：无条件滚到最低——打开对话就该看最新，
    // 不能依赖 nearBottom（长历史从顶部渲染时永不接近底部，粘底逻辑不会触发）。
    const firstPaint = prev === 0 && n > 0
    if (firstPaint) {
      stickToBottom()
      setAtBottom(true)
      setUnread(0)
    } else if (nearBottom()) {
      stickToBottom()
    } else if (n > prev) {
      setUnread((u) => u + (n - prev))
    }
  }, [activityCount, filterKey, jump, nearBottom, selected.length, stickToBottom])

  // 流式的卡在长的时候，人原本贴着底部就继续贴着；往上翻着看时不跟。由那张卡在正文变化时叫
  // （它自己知道什么时候长了），这里不必订阅每一个增量。
  const followLive = useCallback(() => {
    if (nearBottom()) stickToBottom()
  }, [nearBottom, stickToBottom])

  // 没有终稿的一轮：在途（任务在跑）或没等到结论就结束了（任务已结束）。身份行写明它走到哪了
  const renderRound = (key: string, agent: string, process: Message[]) => (
    <AgentCard key={key} agentName={agent}>
      <RoundHeader agentName={agent} displayName={names.get(agent)} phase={active ? 'live' : 'unconcluded'} />
      <RoundSteps process={process} expansion={expansion} runningSeqs={runningTools} pairs={toolPairs} ended={!active} />
    </AgentCard>
  )

  return (
    <div className="relative flex min-h-0 flex-1 flex-col">
      {topic && <DiscussionTopic seqs={topic} messages={bySeq} names={names} username={username}
        onClose={() => setTopicSeq(null)} onJump={jumpTo} />}
      <AgentFilter
        view={view}
        onViewChange={setView}
        names={names}
        agents={activity}
        value={selected}
        onChange={onAgentsChange}
      />

      <div ref={elRef} className="flex-1 overflow-y-auto py-4 pl-2 pr-4" role="region" aria-label="执行轨迹" onScroll={onScroll}>
        {/* 播报区只放落定的行：新落定一行读屏播报一次。还在长的（推理中的轮、流式的那一道）放在区外——
            打字机每一帧都重写正文，放在区内会被当成源源不断的新增内容刷屏 */}
        <div role="log" aria-live="polite" aria-relevant="additions" aria-label="执行记录">
          {view !== 'all' && !activityCount && !showAwaiting && (
            <p className="py-4 text-center text-sm text-text-secondary">当前视图暂无消息</p>
          )}
          {settled.map((r) => {
            if (r.kind === 'round') return renderRound(r.key, r.agent, r.process)
            if (r.kind === 'divider') {
              return (
                <div key={r.key} className="ml-10 my-2 flex items-center gap-3 text-xs text-text-secondary">
                  <span className="h-px flex-1 bg-border" />
                  <span className="flex-shrink-0 tabular-nums">{r.label}</span>
                  <span className="h-px flex-1 bg-border" />
                </div>
              )
            }
            const tag = classifyMessage(r.msg)
            if (tag === 'announcement' || tag === 'notice' || tag === 'unknown') {
              return <SystemCard key={r.key} tag={tag} text={r.msg.content} />
            }
            const anchor = {
              'data-message-seq': r.msg.seq,
              tabIndex: -1,
              className: 'rounded-xl focus:outline-2 focus:outline-accent/50',
            }
            if (tag === 'user' || tag === 'discussion') {
              return (
                <div key={r.key} {...anchor}>
                  <CommandBlock
                    msg={r.msg}
                    username={username}
                    owner={owner}
                    names={names}
                    topic={topicButton(r.msg.seq)}
                    original={bySeq.get(r.msg.metadata?.reply_to ?? -1)}
                    onJump={jumpTo}
                    copied={copiedKey === String(r.msg.seq)}
                    onCopy={() => copy(String(r.msg.seq), r.msg.content)}
                  />
                </div>
              )
            }
            if (tag === 'speech') {
              // 成员在群里的发言或求答：公开发布，不改变任务；求答带它的处境，回复串成话题
              return (
                <div key={r.key} {...anchor}>
                  <AgentCard agentName={authorOf(r.msg)} createdAt={r.msg.created_at}
                    copied={copiedKey === String(r.msg.seq)} onCopy={() => copy(String(r.msg.seq), r.msg.content)}>
                    <SpeechCard msg={r.msg} names={names} live={!!active}
                      actions={<>{topicButton(r.msg.seq)}<ReplyButton msg={r.msg} /></>} />
                  </AgentCard>
                </div>
              )
            }
            if (tag === 'task-status') {
              // 任务生命周期节点 → 居中系统窄条（系统判定无归属）
              return <TaskStatusCard key={r.key} md={r.msg.metadata!} />
            }
            if (tag === 'steering') {
              // 运行中引导的回执 → 同为居中系统窄条（人的操作，不归属任何 agent）。来自群消息的那几步
              // 带着回到原消息的入口
              const from = r.msg.metadata?.message_seq
              const original = from ? bySeq.get(from) : undefined
              return (
                <SteeringCard
                  key={r.key}
                  msg={r.msg}
                  source={original && (
                    <OriginalLink original={original} username={username} names={names} onJump={jumpTo}
                      text={(name) => `来自 ${name} 的消息`} />
                  )}
                />
              )
            }
            if (tag === 'approval') {
              // 要人批准的审批（执行者或评估者要做的调用比中审批规则被拦下）→ 系统节点，就地可批准 / 驳回（状态按审批 ID 现取）
              return <ApprovalCard key={r.key} msg={r.msg} />
            }
            if (tag === 'finding') {
              // 坐实的发现 → 系统节点，按严重度着色。它带着评估者的 agent_name 只因为经评估者坐实：
              // 套上 agent 卡会顶着一个「评估」的头像，看起来像评估者的发言。正式结果要能就地讨论：
              // 与人的消息、各智能体的结论一样可以回复，回复串成话题
              return (
                <div key={r.key} {...anchor} className="max-w-4xl pb-6 pl-10">
                  <FindingCard
                    summary={typeof r.msg.metadata?.summary === 'string' ? r.msg.metadata.summary : ''}
                    severity={typeof r.msg.metadata?.severity === 'string' ? r.msg.metadata.severity : 'info'}
                    host={typeof r.msg.metadata?.host === 'string' ? r.msg.metadata.host : undefined}
                    target={typeof r.msg.metadata?.target === 'string' ? r.msg.metadata.target : undefined}
                  />
                  <div className="mt-1.5 flex flex-wrap items-center gap-2">
                    {topicButton(r.msg.seq)}
                    <ReplyButton msg={r.msg} />
                  </div>
                </div>
              )
            }
            // 助手的回答与任务 agent 的结论同一张卡：头像色环标识身份 + 卡内折叠思考 + 正文
            const name = authorOf(r.msg)
            const copyText = cardCopyText(r)
            return (
              <div key={r.key} {...anchor}>
                <AgentCard
                  agentName={name}
                  createdAt={r.msg.created_at}
                  copied={copiedKey === String(r.msg.seq)}
                  onCopy={copyText ? () => copy(String(r.msg.seq), copyText) : undefined}
                >
                  {tag === 'assistant' ? (
                    // 助手的回答与一轮同构：身份 → 内部思考（折叠）→ 正文
                    <>
                      <CardHeader agentName={name} displayName={names.get(name)} activity="答复"
                        extras={<>
                          {r.msg.metadata?.model && <AnswerModelChip model={r.msg.metadata.model} />}
                          {r.msg.metadata?.reply_to ? originLink(r.msg.metadata.reply_to) : null}
                          {topicButton(r.msg.seq)}
                          <ReplyButton msg={r.msg} />
                        </>} />
                      <div className="mt-2 flex flex-col gap-1.5">
                        {typeof r.msg.metadata?.thinking === 'string' && r.msg.metadata.thinking.trim() !== '' && (
                          <Fold
                            icon={Brain}
                            label="内部思考"
                            text={r.msg.metadata.thinking}
                            foldKey={`msg-${r.msg.seq}:thinking`}
                            expansion={expansion}
                          />
                        )}
                        <Markdown
                          content={linkCitations(r.msg.content, citationAuthor)}
                          className="text-text"
                          onFollow={(href) => { if (isMessageAnchor(href)) jumpTo(anchorSeq(href)) }}
                        />
                      </div>
                    </>
                  ) : (
                    // 一轮由外到内：身份 → 一步一步（想了什么 → 为此调了哪些工具）→ 得出什么
                    <>
                      <RoundHeader
                        agentName={name}
                        displayName={names.get(name)}
                        // 被点名之后的回应轮写明是回应，并给出回到原消息的入口；工作轮说的是哪一件事：执行者的
                        // 动作、评估者验证的假设，点开到图上的那个节点
                        activity={isRespondRound(r.msg) ? '回应' : undefined}
                        action={<>
                          {isRespondRound(r.msg) && r.msg.metadata?.reply_to ? originLink(r.msg.metadata.reply_to)
                            : <RoundSubjectChip subject={r.msg.metadata?.subject} conversationId={conversationId!} />}
                          {topicButton(r.msg.seq)}<ReplyButton msg={r.msg} />
                        </>}
                        round={r.round}
                        inTokens={r.msg.metadata?.in_tokens}
                        outTokens={r.msg.metadata?.out_tokens}
                        latencyMs={r.msg.metadata?.latency_ms}
                      />
                      <RoundSteps
                        process={view === 'conclusions' ? [] : r.process ?? []}
                        expansion={expansion}
                        runningSeqs={runningTools}
                        pairs={toolPairs}
                        ended={!active}
                        conclusion={
                          <RoundConclusion
                            text={r.msg.metadata?.text || r.msg.content}
                            thinking={view === 'conclusions' ? undefined : r.msg.metadata?.thinking}
                            foldKey={`msg-${r.msg.seq}`}
                            expansion={expansion}
                          />
                        }
                      />
                    </>
                  )}
                </AgentCard>
              </div>
            )
          })}
        </div>

        {/* 指令发出、还没有任何回应：谁来回应此刻还不知道（助手的回答或下发成任务），不带头像，
            只占住回应将出现的位置（与智能体卡的气泡同一左缘、同一个样子） */}
        {showAwaiting && (
          <div className="pb-6 pl-10" role="status" aria-live="polite" data-thinking-node>
            <div className="inline-flex items-center gap-2 rounded-xl rounded-tl-md bg-surface px-4 py-3">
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
            <div key={`live-${c.lane}`} data-live-node>
              <LiveLaneCard lane={c.lane} agentName={c.agent} displayName={names.get(c.agent)} onGrow={followLive} />
            </div>
          ),
        )}
      </div>

      {!atBottom && (
        <button
          type="button"
          onClick={scrollToBottom}
          className="absolute inset-x-0 bottom-4 z-10 mx-auto flex w-fit items-center gap-1.5 rounded-lg border border-border bg-surface px-4 py-1.5 text-sm font-medium text-text shadow-lg hover:bg-surface-2"
        >
          <span>{unread > 0 ? `${unread > 99 ? '99+' : unread} 条新动态` : '回到最新'}</span>
          <ArrowDown aria-hidden className="h-4 w-4" />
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
 * 正在流式写的一张卡：只订阅自己这一道（时间线把道的名字给它，自己从状态仓取这一道的内容）。
 * 增量到了只重画这张卡。正文每长一次叫一声 onGrow，时间线据此决定要不要继续贴着底部。
 */
function LiveLaneCard({ lane, agentName, displayName, onGrow }: {
  lane: string
  agentName: string
  displayName?: string
  onGrow: () => void
}) {
  const stream = useConversationStore((s) => s.liveStreams[lane])
  return (
    <AgentCard agentName={agentName}>
      <LiveLane agentName={agentName} displayName={displayName} lane={stream} onGrow={onGrow} />
    </AgentCard>
  )
}

/**
 * 智能体正在流式输出的这一步：身份行在最前，其后是还在写的内部思考，再是还在写的正文——与落定的
 * 卡同一个骨架、同一套间距，落定时只是换成收起的折叠与定稿的正文。
 */
function LiveLane({
  agentName,
  displayName,
  lane,
  onGrow,
}: {
  agentName: string
  displayName?: string
  lane: { thinking: string; text: string }
  /** 显示出来的正文变了（打字机每揭示一帧），或思考长了一段 */
  onGrow: () => void
}) {
  const typed = useTypewriter(lane.text)
  // 正文每揭示一帧、思考每长一段都叫一声：两者都会把底下的内容往下推
  useLayoutEffect(onGrow, [typed, lane.thinking, onGrow])
  return (
    <>
      {agentName === 'assistant' ? (
        <CardHeader agentName={agentName} displayName={displayName} activity="答复" />
      ) : (
        <RoundHeader agentName={agentName} displayName={displayName} phase="live" />
      )}
      <div className="mt-2 flex flex-col gap-1.5">
        {lane.thinking.trim() !== '' && <LiveThinking text={lane.thinking} />}
        <LiveText text={typed} agentName={agentName} />
      </div>
    </>
  )
}
