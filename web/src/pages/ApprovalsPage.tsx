import { useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { X } from 'lucide-react'
import { errorText } from '@/api/client'
import { PageHeader } from '@/components/PageHeader'
import { FilterBar } from '@/components/FilterBar'
import { EmptyState } from '@/components/ui/EmptyState'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { PaginationToolbar } from '@/components/ui/PaginationToolbar'
import { Switch } from '@/components/ui/Switch'
import { Select } from '@/components/ui/Select'
import { toast } from '@/components/ui/toast'
import { useApprovalNotificationsEnabled } from '@/features/governance/approvalNotifications'
import { isActionable } from '@/features/governance/ApprovalPanel'
import { ApprovalRow } from '@/features/governance/ApprovalRow'
import { BatchApprove } from '@/features/governance/BatchApprove'
import { useApprovals } from '@/features/governance/useGovernanceQueries'
import { useTaskDetail } from '@/features/tasks/useTaskQueries'

// 「审批」页（/approvals）：执行者、评估者对外做事时比中审批规则被拦下的调用汇总在这里，跨任务
// 处理（从任务页的「待批准 N」进来时带 ?task=，只看那个任务的）。要人批准的可以逐条批准 / 驳回，也可以勾选后
// 一并批准；「全部」按时间列出处理过的与已收回的。

const TASK_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

export function ApprovalsPage() {
  const [searchParams, setSearchParams] = useSearchParams()
  // 按任务限定（任务页「待批准 N」的落点）：地址栏是单一事实源，清掉参数即回到全部任务
  const rawTask = searchParams.get('task') ?? ''
  const taskId = TASK_ID.test(rawTask) ? rawTask : ''
  const taskQ = useTaskDetail(taskId || null)
  // 限定的那件事是任务：标签写它的目标。读不到时如实说读不到，不一直挂着「加载中」
  const taskLabel = taskQ.data?.goal ?? (taskQ.isError ? '读取失败' : '加载中…')
  const [tab, setTab] = useState<'pending' | 'all'>('pending')
  const [page, setPage] = useState(1)
  const [size, setSize] = useState(50)
  const q = useApprovals({ status: tab, task: taskId || undefined, limit: size, offset: (page - 1) * size })
  const items = q.data?.approvals ?? []
  const total = q.data?.total ?? 0
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const notifications = useApprovalNotificationsEnabled()

  const switchTab = (next: 'pending' | 'all') => {
    setTab(next)
    setPage(1)
    setSelected(new Set())
  }
  const clearTask = () => {
    setSearchParams({}, { replace: true })
    setPage(1)
    setSelected(new Set())
  }
  const toggle = (id: string, on: boolean) =>
    setSelected((cur) => {
      const next = new Set(cur)
      if (on) next.add(id)
      else next.delete(id)
      return next
    })
  const actionable = items.filter(isActionable)
  const checked = [...selected].filter((id) => actionable.some((a) => a.id === id))

  return (
    <div className="flex h-full min-h-0 flex-col">
      <PageHeader title="审批">
        {notifications.supported && (
          <label className="flex items-center gap-2 text-xs text-text-secondary">
            桌面通知
            <Switch
              checked={notifications.enabled}
              aria-label="桌面通知"
              onCheckedChange={(on) =>
                void notifications.set(on).then((ok) => {
                  if (!ok) toast.error('浏览器没有允许通知')
                })
              }
            />
          </label>
        )}
      </PageHeader>
      <FilterBar
        label="审批筛选"
        canReset={tab !== 'pending' || taskId !== ''}
        // 重置回到初始视图：页签与任务限定一起清掉
        onReset={() => {
          if (taskId) setSearchParams({}, { replace: true })
          setTab('pending')
          setPage(1)
          setSelected(new Set())
        }}
        trailing={
          <PaginationToolbar
            page={page}
            pageSize={size}
            total={total}
            totalPages={Math.ceil(total / size)}
            onPageChange={setPage}
            onPageSizeChange={(s) => {
              setSize(s)
              setPage(1)
            }}
            loading={q.isFetching}
          />
        }
      >
        <Select
          aria-label="审批状态"
          className="w-36"
          value={tab}
          onChange={(e) => switchTab(e.target.value === 'all' ? 'all' : 'pending')}
        >
          <option value="pending">待批准</option>
          <option value="all">全部</option>
        </Select>
        {taskId && (
          <span className="inline-flex min-w-0 items-center gap-1 rounded-lg border border-border bg-surface px-2.5 text-xs text-text-secondary">
            <span className="min-w-0 truncate">任务：{taskLabel}</span>
            <button
              type="button"
              onClick={clearTask}
              aria-label="看全部任务的审批"
              className="flex-shrink-0 rounded p-0.5 transition-colors hover:text-text"
            >
              <X aria-hidden className="h-3 w-3" />
            </button>
          </span>
        )}
        {tab === 'pending' && actionable.length > 0 && (
          <BatchApprove ids={checked} onDone={() => setSelected(new Set())} />
        )}
      </FilterBar>
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto flex max-w-4xl flex-col gap-3 px-6 py-6">
          {q.isLoading ? (
            <LoadingState className="py-12" />
          ) : q.isError ? (
            <ErrorState message={errorText(q.error, '读取审批失败')} onRetry={() => void q.refetch()} />
          ) : items.length === 0 ? (
            <EmptyState
              kind="empty"
              noun={tab === 'pending' ? '待批准的审批' : '审批'}
              hint={
                taskId
                  ? '这个任务下没有符合条件的审批。'
                  : '比中审批规则的操作会停下，在这里等你批准。'
              }
            />
          ) : (
            items.map((a) => (
              <ApprovalRow
                key={a.id}
                approval={a}
                selectable={tab === 'pending'}
                checked={selected.has(a.id)}
                onCheck={(on) => toggle(a.id, on)}
              />
            ))
          )}
        </div>
      </div>
    </div>
  )
}
