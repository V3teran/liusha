import { Link } from 'react-router-dom'
import type { TaskSummary } from '@/api/types'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { jumpContext, taskJumps } from '@/features/relations/taskJumps'
import { relativeTime } from '@/lib/format'
import { taskStatusMeta } from '@/lib/taskStatus'
import { Panel, PanelEmpty, PanelLink } from './Panel'

/** 进行中的任务：最新的几条，每条显示目标、所处状态与进度；总数在关键数字里。 */
export function ActiveTasks({
  tasks,
  loading,
  error,
  onRetry,
  total,
  pendingApprovals,
  className,
}: {
  tasks: TaskSummary[]
  loading?: boolean
  error?: string
  onRetry?: () => void
  total: number
  /** 等人处理的审批数：任务停在等人，要处理的事，摆在区块右上角 */
  pendingApprovals: number
  className?: string
}) {
  return (
    <Panel
      title="进行中的任务"
      meta={String(total)}
      className={className}
      // 两个去处并列：「待批准」是此刻要人处理的事，「全部」进任务列表——有待批准的事不该把后一个入口顶掉
      action={
        (pendingApprovals > 0 || total > tasks.length) && (
          <span className="inline-flex items-center gap-3">
            {pendingApprovals > 0 && <PanelLink to="/approvals">待批准 {pendingApprovals}</PanelLink>}
            {total > tasks.length && <PanelLink to="/tasks?status=active">全部</PanelLink>}
          </span>
        )
      }
    >
      {loading ? (
        <LoadingState className="py-6" />
      ) : error ? (
        <ErrorState message={error} onRetry={onRetry} className="py-6" />
      ) : tasks.length === 0 ? (
        <PanelEmpty>暂无进行中的任务，可在「任务」或「工作群」里下发。</PanelEmpty>
      ) : (
        <ul className="-my-1 flex flex-col divide-y divide-border-subtle">
          {tasks.map((t) => {
            const to = taskJumps(jumpContext(t, 'task'), ['task'])[0]?.to ?? '/tasks'
            return (
              <li key={t.id}>
                <Link to={to} className="-mx-2 flex min-w-0 items-start gap-2 rounded-md px-2 py-2 transition-colors hover:bg-surface-2">
                  <span
                    aria-hidden
                    className="mt-1.5 h-1.5 w-1.5 flex-shrink-0 rounded-full"
                    style={{ background: taskStatusMeta(t.status, t.paused).color }}
                  />
                  <span className="min-w-0 flex-1">
                    <span className="block truncate text-sm text-text" title={t.goal}>
                      {t.goal}
                    </span>
                    <span className="mt-0.5 flex flex-wrap gap-x-2 text-xs tabular-nums text-text-secondary">
                      <span>{taskStatusMeta(t.status, t.paused).label}</span>
                      <span>第 {t.round_count} 轮</span>
                      {t.finding_count > 0 && <span>发现 {t.finding_count}</span>}
                      <span>{relativeTime(t.created_at)}开始</span>
                    </span>
                  </span>
                </Link>
              </li>
            )
          })}
        </ul>
      )}
    </Panel>
  )
}
