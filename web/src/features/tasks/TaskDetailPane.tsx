import { useMemo, useState } from 'react'
import { Button } from '@/components/ui/Button'
import { TokenPair } from '@/components/TokenPair'
import { Clock, ListPlus, Pause, PencilLine, Play, Square, X } from 'lucide-react'
import { controlTask } from '@/api/tasks'
import { JumpLinks } from '@/features/relations/TaskJumpLinks'
import { jumpContext, taskJumps } from '@/features/relations/taskJumps'
import { useTaskRun, useTaskUsage } from './useTaskQueries'
import { useLogIndex } from '@/features/logs/useLogIndex'
import type { RoleUsage, TaskSummary } from '@/api/types'
import { SeverityBreakdown } from '@/features/finding/SeverityCounts'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { FIELD_LABEL_CLASS, SECTION_TITLE_CLASS } from '@/components/ui/control'
import { agentAccent, agentLabel, KNOWN_AGENTS } from '@/lib/agentColor'
import { clockDuration, fullTime } from '@/lib/format'
import { taskStatusMeta } from '@/lib/taskStatus'
import { endingLabel } from '@/lib/taskEnding'
import { TaskSettlement } from './TaskSettlement'
import { sourceColor, sourceLabel } from '@/lib/source'
import { goalHead } from './taskColumns'
import { AdjustGoalDialog, AssignActionDialog } from './SteeringDialogs'
import { BatchConstraintsDialog } from './BatchConstraintsDialog'
import { Link } from 'react-router-dom'
import { ErrorState } from '@/components/ui/ErrorState'
import { toast } from '@/components/ui/toast'
import { errorText } from '@/api/client'
import { cn } from '@/lib/utils'
import { useTaskGraph } from '@/features/exploration/useExplorationQueries'
import { FactCorrectionRecord } from '@/features/exploration/FactCorrectionRecord'
import { LoadingState } from '@/components/ui/LoadingState'

interface TaskDetailPaneProps {
  task: TaskSummary | null
  loading: boolean
  error: string
  onRetry: () => void
  onClose: () => void
  /** 控制操作（暂停/继续/停止）完成后的刷新回调。 */
  onOperated?: () => void
  /** 打开来源定时模板（「定时」标记点击）；不传时标记仅展示。 */
  onOpenSchedule?: (scheduleId: string) => void
}

function TaskCorrections({ task }: { task: TaskSummary }) {
  const [open, setOpen] = useState(false)
  return (
    <section aria-label="事实更正">
      <button
        type="button"
        className="text-xs font-medium text-text-secondary underline-offset-2 hover:text-accent hover:underline"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
      >
        {open ? '收起事实更正' : '查看事实更正'}
      </button>
      {open && <CorrectionList task={task} />}
    </section>
  )
}

/** 只在展开时订阅整张图，收起后停止轮询。 */
function CorrectionList({ task }: { task: TaskSummary }) {
  const graph = useTaskGraph(task.id, task.status === 'active' && !task.paused)
  const records = useMemo(() => {
    const nodes = graph.data?.nodes ?? []
    const byId = new Map(nodes.map((node) => [node.id, node]))
    return nodes.flatMap((node) => {
      const correction = node.fact_corrected
      return correction ? [{ node, corrector: byId.get(correction.by_observation), time: Date.parse(correction.at) }] : []
    }).sort((a, b) => b.time - a.time)
  }, [graph.data])
  if (graph.isPending) return <LoadingState className="py-3" />
  if (graph.isError) {
    return <ErrorState className="py-4" message={errorText(graph.error, '读取事实更正失败')} onRetry={() => void graph.refetch()} />
  }
  if (!records.length) return <p className="mt-2 text-xs text-text-tertiary">暂无事实更正</p>
  const context = jumpContext(task, 'task')
  const nodeHref = (explorationNode: string) => taskJumps({ ...context, explorationNode }, ['exploration'])[0].to
  return (
    <ol className="mt-2 divide-y divide-border">
      {records.map(({ node, corrector }) => (
        <li key={node.id} className="py-2">
          <FactCorrectionRecord node={node} corrector={corrector} nodeHref={nodeHref} />
        </li>
      ))}
    </ol>
  )
}

function Kv({ k, children }: { k: string; children: React.ReactNode }) {
  return (
    <div className="grid grid-cols-[84px_1fr] items-baseline gap-x-3 gap-y-1.5 py-0.5 text-sm">
      <dt className={FIELD_LABEL_CLASS}>{k}</dt>
      <dd className="min-w-0 wrap-anywhere text-text">{children}</dd>
    </div>
  )
}

/** 智能体调用情况的先后：登记过的身份按登记顺序在前（规划者、执行者、评估者、监察者），其余（历史压缩等）照接口给的先后。 */
function rolesInOrder(roles: RoleUsage[]): RoleUsage[] {
  const rank = (role: string) => {
    const i = KNOWN_AGENTS.indexOf(role)
    return i === -1 ? KNOWN_AGENTS.length : i
  }
  return [...roles].sort((a, b) => rank(a.role) - rank(b.role))
}

/**
 * 任务详情板（右侧常驻，点行选中驱动）：跳转 + 任务信息 KV + 控制组 + 目标全文。
 * 控制组与表格操作列/对话页头部同一端点、同一语义——详情是检查面，命中区域更大，
 * 表格行内是快捷路径，两面并存。
 *
 * 这里一次只看一个任务，信息以纯文字为主：状态、来源、发现数都是带颜色点的文字，与列表同一套写法——
 * 颜色只落在点和它说明的那个词上。
 */
export function TaskDetailPane({ task, loading, error, onRetry, onClose, onOperated, onOpenSchedule }: TaskDetailPaneProps) {
  // 暂停/继续合并为随 paused 翻转的切换钮（可逆，直接执行）；
  // 只有不可逆的停止过确认弹层（danger 形态）。
  const [confirmStop, setConfirmStop] = useState(false)
  // 运行中引导（调整目标 / 指派动作）：只对进行中（含暂停中）的任务开放。
  const [steering, setSteering] = useState<'goal' | 'action' | 'constraints' | null>(null)
  // 控制请求在途：控制钮禁用，不能连点（连点的第二次多半撞上状态已变，报一个莫名的失败）
  const [controlling, setControlling] = useState(false)
  const doControl = async (action: 'pause' | 'resume' | 'stop') => {
    if (!task || controlling) return
    setControlling(true)
    try {
      await controlTask(task.id, action)
    } catch (e) {
      toast.error(errorText(e, '操作失败'))
      return
    } finally {
      setControlling(false)
    }
    onOperated?.()
  }
  const control = async (action: 'pause' | 'resume' | 'stop') => {
    if (!task) return
    if (action === 'stop') {
      setConfirmStop(true)
      return
    }
    await doControl(action)
  }
  // 用量（智能体调用情况、耗时）：任务进行中每 10 秒跟着刷新
  const usage = useTaskUsage(task?.id ?? null, task?.status === 'active').data
  // 谁在跑这一轮：多副本部署里从任务直接找到它的日志
  const run = useTaskRun(task?.id ?? null, task?.status === 'active').data
  const logs = useLogIndex()
  const runComponent = run?.process ? logs.componentOfFile(run.process) : undefined

  return (
    <div className="flex h-full min-h-0 flex-col border-l border-border bg-surface max-sm:border-l-0">
      <div className="flex items-center gap-2 border-b border-border px-4 py-3">
        <span className="min-w-0 flex-1 truncate text-sm font-semibold text-text" title={task?.goal}>
          {task ? task.goal : '任务详情'}
        </span>
        <button
          type="button"
          onClick={onClose}
          aria-label="关闭详情"
          className="rounded-md px-1.5 py-0.5 text-text-tertiary transition-colors hover:bg-surface-2 hover:text-text"
        >
          <X className="h-4 w-4" />
        </button>
      </div>

      <div className="flex-1 overflow-y-auto px-4 py-4">
        {error ? (
          <ErrorState message={error} onRetry={onRetry} />
        ) : loading && !task ? (
          <div className="space-y-3">
            {Array.from({ length: 6 }).map((_, i) => (
              <span key={i} className="block h-3 animate-pulse rounded bg-surface-2" />
            ))}
          </div>
        ) : task ? (
          <div className="flex flex-col gap-5">
            {/* 跳转排在首位：从任务去对话、发现、探索图与模型调用是最先用到的出口（只看这个任务的）。 */}
            <section>
              <h2 className={cn(SECTION_TITLE_CLASS, 'mb-2')}>跳转</h2>
              <JumpLinks jumps={taskJumps(jumpContext(task, 'task'), ['conversation', 'findings', 'exploration', 'modelCall'])} />
            </section>
            <section>
              <h2 className={cn(SECTION_TITLE_CLASS, 'mb-2')}>任务信息</h2>
              <dl>
                <Kv k="状态">
                  <span
                    className="inline-flex items-center gap-1.5 text-xs"
                    style={{ color: taskStatusMeta(task.status, task.paused).color }}
                  >
                    <span aria-hidden className="h-1.5 w-1.5 rounded-full" style={{ background: taskStatusMeta(task.status, task.paused).color }} />
                    {taskStatusMeta(task.status, task.paused).label}
                  </span>
                </Kv>
                {task.ending && (
                  <Kv k="结束原因">
                    <span className="flex flex-col gap-0.5 text-xs">
                      <span>{endingLabel(task.ending)}</span>
                      {task.ending_note && (
                        <span className="line-clamp-3 break-words text-text-secondary" title={task.ending_note}>
                          {task.ending_note}
                        </span>
                      )}
                    </span>
                  </Kv>
                )}
                <Kv k="来源">
                  <span className="inline-flex items-center gap-1.5 text-xs">
                    <span style={{ color: sourceColor(task.source) }}>{sourceLabel(task.source)}</span>
                    {task.scheduled &&
                      (onOpenSchedule ? (
                        <button
                          type="button"
                          onClick={() => onOpenSchedule(task.schedule_id)}
                          title={`定时触发 · ${task.cron}`}
                          className="inline-flex cursor-pointer items-center gap-1 rounded text-xs text-text-tertiary underline-offset-2 transition-colors hover:text-accent hover:underline"
                        >
                          <Clock className="h-3 w-3" aria-hidden />定时 · 查看模板
                        </button>
                      ) : (
                        <span className="inline-flex items-center gap-1 text-xs text-text-tertiary" title={`定时触发 · ${task.cron}`}>
                          <Clock className="h-3 w-3" aria-hidden />定时
                        </span>
                      ))}
                  </span>
                </Kv>
                <Kv k="场景">
                  <span className="text-xs">
                    {task.scenario ? task.scenario_name : '无场景'}
                    {task.scenario_deleted && <span className="ml-1 text-text-tertiary">（已删除）</span>}
                  </span>
                </Kv>
                <Kv k="批次">
                  <span className="text-xs">
                    {task.assignment_title}（第 {task.assignment_index} / {task.assignment_total} 个）
                  </span>
                </Kv>
                <Kv k="约束">
                  <span className="flex min-w-0 items-start gap-2 text-xs">
                    <span className={task.batch_constraints ? 'whitespace-pre-wrap' : 'text-text-tertiary'}>
                      {task.batch_constraints || '无批次约束（只遵守通用约束）'}
                    </span>
                    <button
                      type="button"
                      onClick={() => setSteering('constraints')}
                      aria-label="修改批次约束"
                      className="flex-shrink-0 cursor-pointer text-text-tertiary underline-offset-2 transition-colors hover:text-accent hover:underline"
                    >
                      修改
                    </button>
                  </span>
                </Kv>
                {task.pending_approvals > 0 && (
                  <Kv k="审批">
                    {/* 落点按任务限定：只看这个任务的审批（跳转规则见 taskJumps） */}
                    <Link
                      to={taskJumps(jumpContext(task, 'task'), ['approvals'])[0].to}
                      className="text-xs text-status-warning underline-offset-2 hover:underline"
                    >
                      待批准 {task.pending_approvals}
                    </Link>
                  </Kv>
                )}
                {/* 智能体调用情况：谁调了多少次模型、多少次工具、各花了多少 token（纯文字，一行一个智能体） */}
                <Kv k="智能体调用">
                  {!usage ? (
                    <span className="text-xs text-text-tertiary">加载中…</span>
                  ) : usage.by_role.length === 0 ? (
                    <span className="text-xs text-text-tertiary">—</span>
                  ) : (
                    <ul className="flex flex-col gap-0.5">
                      {rolesInOrder(usage.by_role).map((r) => (
                        <li key={r.role} className="flex flex-wrap items-center gap-x-2 text-xs">
                          <span className="inline-flex w-12 shrink-0 items-center gap-1.5">
                            <span aria-hidden className="h-1.5 w-1.5 rounded-full" style={{ background: agentAccent(r.role).accent }} />
                            <span className="truncate">{agentLabel(r.role) || r.role}</span>
                          </span>
                          <span className="text-text-secondary">
                            调用 {r.llm_calls} 次 · 工具 {r.tool_calls} 次
                          </span>
                          {(r.tokens.in > 0 || r.tokens.out > 0) && (
                            <TokenPair inTokens={r.tokens.in} outTokens={r.tokens.out} cachedTokens={r.tokens.cached} />
                          )}
                        </li>
                      ))}
                    </ul>
                  )}
                </Kv>
                {task.status === 'active' && run && (
                  <Kv k="执行进程">
                    {run.process ? (
                      runComponent ? (
                        // 日志页按这份日志的组件筛、按任务编号搜：这个任务留下的日志行，行详情里写着来自哪个文件
                        <Link
                          to={`/logs?process=${runComponent}&search=${encodeURIComponent(task.id)}`}
                          className="font-mono text-xs underline-offset-2 hover:text-accent hover:underline"
                          title="查看这个任务的日志"
                        >
                          {run.process}
                        </Link>
                      ) : (
                        // 那份日志文件不在（没开文件日志，或不与 api 共用日志目录）：只写名字
                        <span className="font-mono text-xs">{run.process}</span>
                      )
                    ) : (
                      <span className="text-xs text-text-tertiary">等待 runner 领取</span>
                    )}
                  </Kv>
                )}
                <Kv k="进度">
                  <span className="text-xs tabular-nums">
                    {task.round_count} 轮
                  </span>
                </Kv>
                <Kv k="创建时间">
                  <span className="text-xs tabular-nums" title={fullTime(task.created_at)}>
                    {fullTime(task.created_at)}
                  </span>
                </Kv>
                <Kv k="结束时间">
                  <span className="text-xs tabular-nums" title={task.ended_at ? fullTime(task.ended_at) : undefined}>
                    {task.ended_at ? fullTime(task.ended_at) : '—'}
                  </span>
                </Kv>
                <Kv k="耗时">
                  <span className="text-xs tabular-nums">
                    {/* 与对话页顶栏同一个口径、同一种写法（扣除续接前的停顿）；用量还没回来时先按起止时间估，
                        写法不变，数值到了也不跳宽度 */}
                    {usage
                      ? clockDuration(usage.elapsed_ms)
                      : task.ended_at
                        ? clockDuration(new Date(task.ended_at).getTime() - new Date(task.created_at).getTime())
                        : '—'}
                  </span>
                </Kv>
                <Kv k="发现">
                  <SeverityBreakdown counts={task.findings_by_severity} />
                </Kv>
                <Kv k="结算">
                  <TaskSettlement taskId={task.id} live={task.status === 'active'} />
                </Kv>
              </dl>

              {/* 详情是检查面：控制组恒显、任务结束后禁用并在下方说明原因（表格操作列只在进行中出现）。
                  暂停/继续合并为随 paused 翻转的单切换钮，停止独立。 */}
              <div className="mt-4 flex gap-2">
                <Button
                  variant="secondary"
                  size="sm"
                  className="flex-1"
                  disabled={task.status !== 'active' || controlling}
                  onClick={() => void control(task.paused ? 'resume' : 'pause')}
                  title={task.status !== 'active' ? '任务已结束' : task.paused ? '继续（从探索图进度恢复执行）' : '暂停（保留进度，可随时继续）'}
                >
                  {task.paused ? <Play /> : <Pause />}
                  {task.paused ? '继续任务' : '暂停任务'}
                </Button>
                <Button
                  variant="danger"
                  size="sm"
                  className="flex-1"
                  disabled={task.status !== 'active' || controlling}
                  onClick={() => void control('stop')}
                  title={task.status !== 'active' ? '任务已结束' : '停止（终态，可重新下发）'}
                >
                  <Square className="fill-current" />
                  停止任务
                </Button>
              </div>
            </section>

            <TaskCorrections key={task.id} task={task} />

            <section aria-labelledby="task-goal-heading">
              <h2 id="task-goal-heading" className={cn(SECTION_TITLE_CLASS, 'mb-2')}>
                目标
              </h2>
              <div className="whitespace-pre-wrap break-words rounded-lg border border-border bg-surface-2 px-3 py-2 text-xs leading-relaxed text-text-secondary">
                {task.goal}
              </div>
              {/* 运行中引导：修正往哪跑（与上方控制组「跑不跑」分开）。已结束的任务在对话里续接。 */}
              <div className="mt-2 flex gap-2">
                <Button
                  variant="secondary"
                  size="sm"
                  className="flex-1"
                  disabled={task.status !== 'active'}
                  onClick={() => setSteering('goal')}
                >
                  <PencilLine />
                  调整目标
                </Button>
                <Button
                  variant="secondary"
                  size="sm"
                  className="flex-1"
                  disabled={task.status !== 'active'}
                  onClick={() => setSteering('action')}
                >
                  <ListPlus />
                  指派动作
                </Button>
              </div>
              {task.status !== 'active' && (
                <p className="mt-1.5 text-2xs text-text-tertiary">任务已结束，可在工作群中续接</p>
              )}
            </section>

          </div>
        ) : null}
      </div>

      {task && steering === 'goal' && (
        <AdjustGoalDialog task={task} open onOpenChange={(o) => !o && setSteering(null)} />
      )}
      {task && steering === 'action' && (
        <AssignActionDialog task={task} open onOpenChange={(o) => !o && setSteering(null)} />
      )}
      {task && steering === 'constraints' && (
        <BatchConstraintsDialog
          open
          onOpenChange={(o) => !o && setSteering(null)}
          assignmentId={task.assignment_id}
          assignmentTitle={task.assignment_title}
          assignmentTotal={task.assignment_total}
          current={task.batch_constraints}
        />
      )}

      {/* 停止确认：与对话页头部/表格操作列同一文案与语义。 */}
      <ConfirmDialog
        open={confirmStop}
        onOpenChange={setConfirmStop}
        title="停止任务"
        danger
        confirmLabel="确认停止"
        message={
          task
            ? `任务「${goalHead(task.goal)}」将落终态，进行中的智能体立即退出（可重新下发）。`
            : ''
        }
        onConfirm={() => void doControl('stop')}
      />
    </div>
  )
}
