import { useSearchParams } from 'react-router-dom'
import { RotateCw } from 'lucide-react'
import { PageHeader } from '@/components/PageHeader'
import { Button } from '@/components/ui/Button'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { ActiveTasks } from '@/features/overview/ActiveTasks'
import { FindingClasses } from '@/features/overview/FindingClasses'
import { HealthStrip } from '@/features/overview/HealthStrip'
import { OpenFindings } from '@/features/overview/OpenFindings'
import { Targets } from '@/features/overview/Targets'
import { FindingsTrend, UsageTrend } from '@/features/overview/Trends'
import { useActiveTasks, useOverviewHealth, useOverviewSnapshot } from '@/features/overview/useOverviewQueries'
import { useLogIndex } from '@/features/logs/useLogIndex'
import { RANGE_DAYS } from '@/features/overview/RangePills'
import { clockTime } from '@/lib/format'
import { errorText } from '@/api/client'

// 概览页（/overview）：平台此刻的全貌——组件能不能干活、有多少问题待处理、集中在哪些类型、
// 哪个目标最需要先看、什么在跑、近期产出与消耗。每块回答一个别处回答不了的问题，不重复。只读，停在页面上时定时刷新；每块都链到承载完整数据的页面。
export function OverviewPage() {
  // 趋势时间窗进 URL（?days=7|14|30，缺省 14）：改档位是用户主动的筛选，新增一条历史。
  const [searchParams, setSearchParams] = useSearchParams()
  const rawDays = Number(searchParams.get('days'))
  const days = (RANGE_DAYS as readonly number[]).includes(rawDays) ? rawDays : 14
  const setDays = (d: number) =>
    setSearchParams((prev: URLSearchParams) => {
      const next = new URLSearchParams(prev)
      next.set('days', String(d))
      return next
    })
  const snapshot = useOverviewSnapshot(days)
  const health = useOverviewHealth()
  const active = useActiveTasks()
  const logs = useLogIndex()
  const snap = snapshot.data
  const refreshing = snapshot.isFetching || health.isFetching || active.isFetching
  const refresh = () => {
    void snapshot.refetch()
    void health.refetch()
    void active.refetch()
  }

  return (
    <div className="flex h-full min-h-0 flex-col">
      <PageHeader title="概览">
        {snap && (
          <span className="text-xs tabular-nums text-text-tertiary" aria-live="polite">
            更新于 {clockTime(snap.generated_at)}
          </span>
        )}
        <Button variant="secondary" size="sm" className="w-9 px-0" aria-label="刷新" title="刷新" onClick={refresh}>
          <RotateCw className={refreshing ? 'motion-safe:animate-spin' : undefined} />
        </Button>
      </PageHeader>

      <div className="min-h-0 flex-1 overflow-y-auto px-6 py-4">
        {/* 限宽、靠左：与页头同一条左缘；大屏上不居中 */}
        <div className="flex max-w-[1400px] flex-col gap-4">
          {health.data ? (
            <HealthStrip health={health.data} logs={logs} />
          ) : health.isError ? (
            <ErrorState title="组件状态读取失败" onRetry={() => void health.refetch()} className="py-6" />
          ) : null}

          {snapshot.isPending ? (
            <LoadingState />
          ) : snapshot.isError || !snap ? (
            <ErrorState
              message={errorText(snapshot.error, '加载失败')}
              onRetry={() => void snapshot.refetch()}
            />
          ) : (
            // 六个区块回答六个问题，按「要处理什么 → 在哪里、什么在跑 → 近期走势」读下来。每个区块
            // 只列排行的前几条（接口限量），随内容伸展、不做内部滚动；整页滚动看完。
            //
            // 一排的高度由其中最高的区块决定。同排放高度相近的，并各贴各的内容高度（items-start）：
            // 矮的（多半是进行中的任务）与长表同排时，它身上会留出一大片空白，整页也被拉长。
            //   ≥ 1280：待处理发现 | 发现类型 → 目标（整行：表格要宽度）→ 进行中的任务 | 两张趋势
            //   1024–1279：同上，但目标、进行中的任务各占一行（放不下一排），两张趋势仍并排
            //   < 1024：单列，依次向下
            <div className="grid grid-cols-1 items-start gap-4 lg:grid-cols-12">
              <OpenFindings open={snap.findings.open} className="lg:col-span-5 2xl:col-span-4" />
              <FindingClasses classes={snap.findings.classes} className="lg:col-span-7 2xl:col-span-8" />
              <Targets targets={snap.targets} className="lg:col-span-12" />
              <ActiveTasks
                tasks={active.data?.items ?? []}
                loading={active.isPending}
                error={active.isError ? errorText(active.error, '任务列表加载失败') : undefined}
                onRetry={() => void active.refetch()}
                total={snap.tasks.running + snap.tasks.paused}
                pendingApprovals={snap.tasks.pending_approvals ?? 0}
                className="lg:col-span-12 xl:col-span-4"
              />
              <FindingsTrend
                daily={snap.window.days === days ? snap.findings.daily : undefined}
                days={days}
                onDaysChange={setDays}
                className="lg:col-span-6 xl:col-span-4"
              />
              <UsageTrend
                usage={snap.window.days === days ? snap.usage : undefined}
                days={days}
                onDaysChange={setDays}
                className="lg:col-span-6 xl:col-span-4"
              />
            </div>
          )}
        </div>
      </div>
    </div>
  )
}
