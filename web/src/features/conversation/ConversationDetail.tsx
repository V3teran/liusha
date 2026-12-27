import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { useSearchParams } from 'react-router-dom'
import { WorkgroupContext, type WorkgroupPanel } from '@/features/workgroup/useWorkgroup'
import { useWorkgroupQuery } from '@/features/workgroup/useWorkgroupQueries'
import { AnnouncementBar, WorkgroupButtons, WorkgroupDrawer } from '@/features/workgroup/WorkgroupDrawer'
import { MessagesSquare, Pause, Play, Square } from 'lucide-react'
import { listMessages } from '@/api/conversations'
import { controlTask } from '@/api/tasks'
import { ApiError, errorText } from '@/api/client'
import { taskKeys, useTaskDetail, useTaskRun, useTaskUsage } from '@/features/tasks/useTaskQueries'
import { conversationKeys, useConversation } from './useConversationQueries'
import { useConversationStore } from '@/stores/conversation'
import { openConversationStream, type StreamHandle, type StreamStatus } from '@/features/conversation/eventStream'
import { useStopwatch } from '@/hooks/useStopwatch'
import { clockDuration, fullTime, humanTokens } from '@/lib/format'
import { TokenPair } from '@/components/TokenPair'
import { cn } from '@/lib/utils'
import { Composer } from './Composer'
import { TimelineThread } from './TimelineThread'
import { assistantChoiceOf } from './useAssistantModels'
import { Button } from '@/components/ui/Button'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { EmptyState } from '@/components/ui/EmptyState'
import { ErrorState } from '@/components/ui/ErrorState'
import { toast } from '@/components/ui/toast'

interface ConversationDetailProps {
  convId?: string
  source: 'direct' | 'proxy'
  onStarted: (convId: string) => void
  onRunningChanged: () => void
  /** 执行轨迹按哪些智能体筛选（页面 URL 上的 agent）；空 = 全部 */
  agents: string[]
  onAgentsChange: (names: string[]) => void
  /** 放在顶栏最前面的控件（宽屏下页面放「收起 / 展开对话列表」的开关）；没有对话时由页面自己放 */
  leading?: ReactNode
}


// 会话详情主区（主从双栏的「从」）：给定 convId，渲染其作战轨迹 + 顶栏（发起时间、用量、耗时与
// 控制组）+ 插话框。
// 人工下发(direct) 与 代理捕获(proxy) 两页共用此组件——统一骨架，右侧渲染同一 TimelineThread
// （多代理→脊柱缩进分叉；单代理→自然扁平），差异由数据本身表达，不做两套渲染器。
//
// 对话只是通道：消息与时间线属于对话；状态、暂停、用量与控制都属于对话所属的任务，
// 按任务 ID 取（普通会话没有任务，不显示这些）。
//
// 去处（任务、发现、探索图、模型调用）都在对话列表行的「⋯」菜单里，顶栏不放。
export function ConversationDetail({ convId, source, onStarted, onRunningChanged, agents, onAgentsChange, leading }: ConversationDetailProps) {
  // 仓里的动作是稳定引用，随用随取（store()）；这里不订阅整个仓——不带选择器地订阅，仓里任何变化
  // （流式回答的每一个增量）都会让整页重渲染，长会话里主线程就是这么被占满的。要用的状态各订阅各的。
  const store = useConversationStore.getState
  const messages = useConversationStore((s) => s.messages)
  const lastSeq = useConversationStore((s) => s.lastSeq)
  const [loading, setLoading] = useState(false)
  // 加载失败分两态：missing = 对话不存在（已删除的旧深链，重试无意义）；failed = 可重试的故障。
  const [loadError, setLoadError] = useState<'missing' | 'failed' | null>(null)
  const [streamStatus, setStreamStatus] = useState<StreamStatus>('open')
  const handleRef = useRef<StreamHandle | null>(null)
  const refreshDebounceRef = useRef<number | undefined>(undefined)
  const queryClient = useQueryClient()
  // 会话代际：每次打开会话与卸载都 +1。异步请求返回时代际已变 = 用户已切走或页面已离开，
  // 结果必须丢弃——否则迟到的历史会在卸载后重建 SSE、迟到的补拉会混进新会话。
  // （只比 convId 不够：卸载不改变 convId，同一会话重进也不改变。）
  const generationRef = useRef(0)

  const hasConv = !!convId
  const conversationStart = messages[0]?.created_at ?? ''
  // 所属任务（普通会话为空；提问转为执行时中途关联上，见下方的事件驱动刷新）
  const convQuery = useConversation(convId ?? '')
  const taskId = convQuery.data?.task_id || ''
  // 打开着的对话在别处被删掉（另一个标签页、接口）：刷新对话时服务端回 404。与打开时就不存在
  // 同一个结局——关掉实时流（它连的是已经不在的对话），显示「对话不存在」，不再替它发请求。
  const convGone = convQuery.error instanceof ApiError && convQuery.error.status === 404
  useEffect(() => {
    if (!convGone) return
    generationRef.current++
    handleRef.current?.close()
    handleRef.current = null
    setLoading(false)
    setLoadError('missing')
  }, [convGone])
  const { query: workgroup, context } = useWorkgroupQuery(taskId && !convGone ? convId ?? '' : '', messages)
  const [params, setParams] = useSearchParams()
  const panel = params.get('panel')
  const setPanel = (value?: WorkgroupPanel) => setParams((prev) => {
    const next = new URLSearchParams(prev)
    if (value) next.set('panel', value)
    else next.delete('panel')
    return next
  })
  const task = useTaskDetail(taskId || null).data
  // 给助手选的模型跟着会话走。只在会话详情变了的时候重算：这个组件每秒都在重渲染（顶栏的耗时），每次都
  // 给输入框一个新的对象的话，输入框就跟着每秒重算一遍
  const assistantChoice = useMemo(() => (convQuery.data ? assistantChoiceOf(convQuery.data) : undefined), [convQuery.data])
  // 场景控件：新对话、或已加载且尚未绑定任务的对话由用户选；绑定了任务则只读展示
  // 任务建时快照的场景（进行中与已完成的任务都不能改场景，但控件不消失）。
  const scenarioControl = !convId || (!!convQuery.data && !taskId)
    ? { mode: 'pick' as const }
    : {
        mode: 'locked' as const,
        label:
          task === undefined
            ? '加载中…'
            : task.scenario
              ? task.scenario_deleted
                ? `${task.scenario_name}（已删除）`
                : task.scenario_name
              : '无场景',
      }
  // 任务三档运行态：active（含暂停子态）/ 终态 / 无任务。控制组与状态文案据此派生。
  const taskActive = hasConv && !!taskId && task?.status === 'active'
  const paused = taskActive && !!task?.paused
  const scanning = taskActive && !paused
  // 当前轮的状态来自只读接口。任务 active 包括排队和停驻，不能据此宣布已经开始；排队没有时间线
  // 节点，只在顶栏下提示一句。开始运行由时间线上的「任务已开始」交代，这里不重复。
  const currentRun = useTaskRun(taskId || null, scanning)
  const runNotice = scanning && currentRun.isSuccess && !currentRun.isPlaceholderData && currentRun.data?.status === 'pending'
    ? '本轮已排队，尚未开始'
    : null
  const usage = useTaskUsage(taskId || null, taskActive).data
  // 顶栏的耗时逐秒走：以服务端的累计时长为基准在本地走秒（用量 10 秒才轮询一次，直接显示它的值会一格一格跳）。
  // 暂停中也走：服务端的耗时是发起以来的墙钟，只扣续接前的停顿
  const elapsed = useStopwatch(usage?.elapsed_ms, taskActive)

  // 事件驱动刷新：每有新消息落定（seq 增长）防抖 800ms 重取对话（可能刚关联上任务）与任务的
  // 状态、用量；任务进行中另有轮询兜底「最后一条消息之后的状态翻转」。
  const refreshKeysRef = useRef({ convId, taskId })
  refreshKeysRef.current = { convId, taskId }
  const scheduleRefresh = useCallback(() => {
    if (refreshDebounceRef.current) clearTimeout(refreshDebounceRef.current)
    refreshDebounceRef.current = window.setTimeout(() => {
      const { convId: c, taskId: t } = refreshKeysRef.current
      if (c) void queryClient.invalidateQueries({ queryKey: conversationKeys.detail(c) })
      if (t) {
        void queryClient.invalidateQueries({ queryKey: taskKeys.detail(t) })
        void queryClient.invalidateQueries({ queryKey: taskKeys.usage(t) })
      }
    }, 800)
  }, [queryClient])

  const resetToEmpty = useCallback(() => {
    handleRef.current?.close()
    handleRef.current = null
    store().reset()
    setStreamStatus('open')
    setLoading(false)
    setLoadError(null)
  }, [store])

  const open = useCallback(
    async (convId: string) => {
      const gen = ++generationRef.current
      handleRef.current?.close()
      store().reset(convId)
      setLoadError(null)
      setLoading(true)
      setStreamStatus('open')
      let history
      try {
        history = await listMessages(convId)
      } catch (e) {
        if (generationRef.current === gen) {
          setLoading(false)
          setLoadError(e instanceof ApiError && e.status === 404 ? 'missing' : 'failed')
        }
        return
      }
      if (generationRef.current !== gen) return // 期间切了会话或已卸载→丢弃这批历史，不建连接
      setLoading(false)
      store().ingestHistory(convId, history)
      handleRef.current = openConversationStream(convId, store(), setStreamStatus, history.at(-1)?.seq ?? 0)
    },
    [store],
  )

  // convId 变化即切会话（含切到 undefined=新建态）。
  useEffect(() => {
    if (convId) void open(convId)
    else resetToEmpty()
    return () => {
      generationRef.current++
      handleRef.current?.close()
      // 还没到点的刷新是为这个对话排的：切走（含删掉了它、卸载）之后不再替它发请求
      if (refreshDebounceRef.current) clearTimeout(refreshDebounceRef.current)
      refreshDebounceRef.current = undefined
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [convId])

  // 每有新消息落定（seq 增长）→防抖刷新。
  useEffect(() => {
    if (lastSeq > 0) scheduleRefresh()
  }, [lastSeq, scheduleRefresh])

  // 运行态翻转→通知父刷新左列表状态点（无需手动点 ↻）。
  const prevScanningRef = useRef(scanning)
  useEffect(() => {
    if (prevScanningRef.current !== scanning) onRunningChanged()
    prevScanningRef.current = scanning
  }, [scanning, onRunningChanged])

  const tokenTotal = usage ? usage.tokens.in + usage.tokens.out : 0
  const tokenTip = usage
    ? [
        `输入 ${humanTokens(usage.tokens.in)}`,
        `输出 ${humanTokens(usage.tokens.out)}`,
        `其中缓存命中 ${humanTokens(usage.tokens.cached)}`,
        `合计 ${humanTokens(tokenTotal)}`,
        `${usage.llm_calls} 次模型调用`,
      ].join(' · ')
    : ''
  // 几个耗时同一种写法，与屏幕上的数字对得上
  const durationTip = usage
    ? [
        `墙钟 ${clockDuration(elapsed ?? 0)}（发起到现在，续接前的停顿不计）`,
        `工作时间 ${clockDuration(usage.llm_latency_ms + usage.tool_duration_ms)}（各调用并行累加，可能大于墙钟）`,
        `模型 ${clockDuration(usage.llm_latency_ms)} · 工具 ${clockDuration(usage.tool_duration_ms)} · ${usage.tool_calls} 次工具调用`,
      ].join(' · ')
    : ''

  const handleStarted = (convId: string) => onStarted(convId)
  // 已经发布的消息由 SSE 和增量补拉互相兜底；补拉失败不能把已发布误报成发送失败。
  const handleAppended = async (afterSeq: number) => {
    if (!convId) return
    const gen = generationRef.current
    try {
      const msgs = await listMessages(convId, afterSeq)
      if (generationRef.current !== gen) return
      for (const m of msgs) store().ingest(m)
    } catch {
      if (generationRef.current === gen) toast.error('消息已发送，补拉记录失败，请刷新查看')
    }
  }
  const retryLoad = () => {
    if (convId) void open(convId)
  }
  // 任务控制（暂停/继续/停止）：与任务页操作列同一端点、同一语义。会话是
  // 实时观战的驾驶舱，控制组与任务页 parity——只有停止没有暂停的驾驶舱是
  // 不完整的控制面。失败就地告警（全站无 toast 的就近反馈惯例）。
  // 暂停/继续是同一可逆状态转换的两个方向，合并为随状态翻转的单切换钮；
  // 只有不可逆的停止过确认弹层（原生 confirm 无法套 Token）。
  const [confirmStop, setConfirmStop] = useState(false)
  const doControl = async (action: 'pause' | 'resume' | 'stop') => {
    if (!taskId) return
    try {
      await controlTask(taskId, action)
    } catch (e) {
      toast.error(errorText(e, '操作失败'))
      return
    }
    await queryClient.invalidateQueries({ queryKey: taskKeys.detail(taskId) })
  }
  const control = async (action: 'pause' | 'resume' | 'stop') => {
    if (action === 'stop') {
      setConfirmStop(true)
      return
    }
    await doControl(action)
  }


  return (
    <section className="flex h-full min-h-0 min-w-0 flex-col">
      {hasConv && (
        <div className="flex flex-shrink-0 flex-wrap items-center justify-between gap-x-4 gap-y-2 whitespace-nowrap border-b border-border px-4 py-2">
          <div className="inline-flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
            {/* 任务状态不在这里：对话列表的那一行已经带着状态，顶栏再写一遍是重复。 */}
            {leading}
            {convQuery.data && !loadError && (
              <WorkgroupButtons hasTask={!!taskId} group={context?.group} onOpen={setPanel} />
            )}
            {streamStatus === 'reconnecting' && (
              <span className="inline-flex items-center gap-1.5 text-xs text-status-warning" title="实时连接断开，正在自动重连…">
                <span className="h-3 w-3 animate-spin rounded-full border-2 border-status-warning/40 border-t-status-warning" />
                重连中…
              </span>
            )}
          </div>
          <div className="inline-flex flex-wrap items-center gap-x-3 gap-y-1">
            {/* 顶栏的几项同一种写法：浅色的标签，深色等宽的数值（正文字体的等宽数字，不用等宽字体） */}
            {conversationStart && (
              <span className="inline-flex items-baseline gap-1.5 text-xs">
                <span className="text-text-secondary">发起</span>
                <span className="text-text tabular-nums">{fullTime(conversationStart)}</span>
              </span>
            )}
            <span className="inline-flex items-center gap-2">
              {usage && tokenTotal > 0 && (
                <span className="inline-flex flex-wrap items-center gap-x-3 gap-y-1">
                  <span className="inline-flex items-baseline gap-1.5 text-xs" title={tokenTip}>
                    <span className="text-text-secondary">Token</span>
                    <span className="text-text">
                      <TokenPair inTokens={usage.tokens.in} outTokens={usage.tokens.out} cachedTokens={usage.tokens.cached} />
                    </span>
                  </span>
                  <span className="inline-flex items-baseline gap-1.5 text-xs" title={durationTip}>
                    <span className="text-text-secondary">耗时</span>
                    <span className="text-text tabular-nums">{clockDuration(elapsed ?? 0)}</span>
                  </span>
                </span>
              )}
              {/* 控制组与任务表格同一门控：任务 active 才出现（终态行不渲染，
                  状态点已表达终态）；普通会话（无任务对象）同样不渲染。
                  暂停/继续合并为单切换钮（同一可逆转换的两个方向），停止独立。 */}
              {taskActive && (
                <>
                  <Button
                    variant="secondary"
                    size="xs"
                    className="w-7 px-0"
                    onClick={() => void control(paused ? 'resume' : 'pause')}
                    aria-label={paused ? '继续任务' : '暂停任务'}
                    title={paused ? '继续（从探索图进度恢复执行）' : '暂停（保留进度，可随时继续）'}
                  >
                    {paused ? <Play /> : <Pause />}
                  </Button>
                  <Button
                    variant="danger"
                    size="xs"
                    className="w-7 px-0"
                    onClick={() => void control('stop')}
                    aria-label="停止任务"
                    title="停止（终态，可重新下发）"
                  >
                    <Square className="fill-current" />
                  </Button>
                </>
              )}
            </span>
          </div>
        </div>
      )}

      {!loadError && context && (
        <button type="button" onClick={() => setPanel('members')}
          className="flex w-full shrink-0 items-center gap-3 overflow-hidden border-b border-border px-4 py-2 text-left text-xs text-text-secondary hover:bg-surface-2">
          <span className="sr-only">查看群成员：</span>
          <span className="min-w-0 truncate font-medium text-text">{convQuery.data?.title || '工作群'}</span>
          <span className="min-w-0 flex-1 truncate">
            {[context.group.can_manage ? '你 · 群主' : context.group.owner ? `${context.group.owner} · 群主` : '群主待确认',
              '助手', ...context.group.members.map((m) => m.name)].join('　')}
          </span>
        </button>
      )}
      {!loadError && runNotice && (
        <p role="status" className="shrink-0 py-1.5 text-center text-xs text-text-secondary">{runNotice}</p>
      )}
      {!loadError && <AnnouncementBar group={context?.group} onOpen={setPanel} />}
      {convId && convQuery.data && !loadError && (panel === 'members' || (panel === 'announcement' && taskId)) && (
        <WorkgroupDrawer
          key={convId}
          id={convId}
          panel={panel}
          task={!task ? 'unknown' : task.status !== 'active' ? 'ended' : paused ? 'paused' : 'running'}
          taskId={taskId}
          hasTask={!!taskId}
          group={context?.group}
          error={workgroup.error}
          onRetry={() => void workgroup.refetch()}
          onClose={() => setPanel()}
          agents={agents}
          onAgentsChange={onAgentsChange}
        />
      )}

      {loadError ? (
        loadError === 'missing' ? (
          <ErrorState title="会话不存在" message="它可能已被删除，从左侧重新选择一个会话。" className="min-h-0 flex-1" />
        ) : (
          <ErrorState
            title="加载会话失败"
            message="无法拉取历史消息，可能是网络或服务暂时不可用。"
            onRetry={retryLoad}
            className="min-h-0 flex-1"
          />
        )
      ) : loading ? (
        <div className="flex flex-1 min-h-0 flex-col gap-4 overflow-hidden px-4 py-5" aria-busy="true" aria-label="正在加载会话">
          {[1, 2, 3, 4, 5].map((n) => (
            <div key={n} className={cn('flex max-w-[60%] flex-col gap-1.5', n % 2 === 0 && 'self-end items-end')}>
              <div className="h-3 w-[180px] animate-pulse rounded-md bg-surface-2" />
              <div className="h-3 w-[260px] animate-pulse rounded-md bg-surface-2" />
              <div className="h-3 w-[120px] animate-pulse rounded-md bg-surface-2" />
            </div>
          ))}
        </div>
      ) : hasConv || messages.length > 0 ? (
        <WorkgroupContext.Provider value={context}>
          <TimelineThread active={scanning} agents={agents} onAgentsChange={onAgentsChange} />
        </WorkgroupContext.Provider>
      ) : source === 'proxy' ? (
        /* 代理捕获没有发起入口：未选中批次就是普通的「未选择」空态 */
        <EmptyState
          kind="unselected"
          noun="代理批次"
          hint="选择一个批次查看分析过程。"
          className="min-h-0 flex-1"
        />
      ) : (
        /* 人工下发的新对话：发起引导（对话框就在下方），不是空态 */
        <div className="flex flex-1 min-h-0 items-center justify-center p-6">
          <div className="flex max-w-[420px] flex-col items-center text-center text-text-secondary">
            {/* 图标圆与全站空态同一种（中性的底与图标） */}
            <span className="flex h-11 w-11 items-center justify-center rounded-full bg-surface-2 text-text-tertiary">
              <MessagesSquare aria-hidden className="h-5 w-5" />
            </span>
            <h2 className="mb-1.5 mt-3 text-base font-semibold text-text">开始新会话</h2>
            <p className="text-sm leading-relaxed">
              先和助手聊聊。发出要执行的任务后，这里就成为工作群。
            </p>
          </div>
        </div>
      )}

      {/* 输入框恒渲染：会话界面框架不随数据缺失消失。代理捕获未选批次时
          禁用（无可附着会话），placeholder 引导先选批次。 */}
      <WorkgroupContext.Provider value={context}>
        <Composer
          convId={convId}
          disabled={source === 'proxy' && !hasConv}
          placeholder={
            source === 'proxy' && !hasConv ? '选择代理批次后，可在这里插话追问…' : undefined
          }
          scenarioControl={scenarioControl}
          scenarioChoice={convQuery.data ? convQuery.data.scenario ?? null : undefined}
          assistantChoice={assistantChoice}
          taskId={taskId || undefined}
          onStarted={handleStarted}
          onAppended={handleAppended}
        />
      </WorkgroupContext.Provider>

      {/* 停止确认：不可逆操作走 danger 形态；暂停/继续可逆不设确认。 */}
      <ConfirmDialog
        open={confirmStop}
        onOpenChange={setConfirmStop}
        title="停止任务"
        danger
        confirmLabel="确认停止"
        message="任务将落终态，进行中的智能体立即退出（可重新下发）。"
        onConfirm={() => void doControl('stop')}
      />
    </section>
  )
}
