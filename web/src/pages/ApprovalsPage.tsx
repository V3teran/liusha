import { useState } from 'react'
import { errorText } from '@/api/client'
import { PageHeader } from '@/components/PageHeader'
import { FilterBar } from '@/components/FilterBar'
import { EmptyState } from '@/components/ui/EmptyState'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { PaginationToolbar } from '@/components/ui/PaginationToolbar'
import { Switch } from '@/components/ui/Switch'
import { Select } from '@/components/ui/Select'
import { CHECKBOX_CLASS } from '@/components/ui/control'
import { toast } from '@/components/ui/toast'
import { useApprovalNotificationSetting } from '@/features/governance/useApprovalNotifications'
import { isActionable } from '@/features/governance/ApprovalPanel'
import { ApprovalRow } from '@/features/governance/ApprovalRow'
import { BatchApprove } from '@/features/governance/BatchApprove'
import { useApprovals } from '@/features/governance/useGovernanceQueries'
import { ScopeChip } from '@/features/relations/ScopeChip'
import { useUrlFilterFields, useUrlPageState } from '@/hooks/useUrlPageState'

// 「审批」页（/approvals）：执行者、评估者对外做事时比中审批规则被拦下的调用汇总在这里，跨任务
// 处理（从任务页的「待批准 N」进来时带 ?task=，只看那个任务的）。要人批准的可以逐条批准 / 驳回，也可以勾选后
// 一并批准；「全部」按时间列出处理过的与已收回的。页签、任务范围与分页都在地址栏里：刷新、后退、分享照旧。

const TASK_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

export function ApprovalsPage() {
  // status 空 = 待批准（初始视图），all = 全部
  const { filters, setFilters, resetFilters } = useUrlFilterFields({ status: 'status', task: 'task' })
  const { page, size, setPage, setSize } = useUrlPageState()
  const tab = filters.status === 'all' ? 'all' : 'pending'
  const taskId = TASK_ID.test(filters.task) ? filters.task : ''
  const q = useApprovals({ status: tab, task: taskId || undefined, limit: size, offset: (page - 1) * size })
  const items = q.data?.approvals ?? []
  const total = q.data?.total ?? 0
  // 与审批规则页同一套词：checked 是勾过的编号，selected 是这一页里勾着、还要人批准的那几条
  const [checked, setChecked] = useState<ReadonlySet<string>>(new Set())
  const notifications = useApprovalNotificationSetting()

  const toggle = (id: string, on: boolean) =>
    setChecked((cur) => {
      const next = new Set(cur)
      if (on) next.add(id)
      else next.delete(id)
      return next
    })
  // 勾选只认这一页里还要人批准的（别处处理掉的、换了页的不留在选择里）
  const actionable = items.filter(isActionable)
  const selected = actionable.filter((a) => checked.has(a.id))
  const allChecked = actionable.length > 0 && selected.length === actionable.length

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
        onReset={resetFilters}
        trailing={
          <PaginationToolbar
            page={page}
            pageSize={size}
            total={total}
            totalPages={Math.ceil(total / size)}
            onPageChange={setPage}
            onPageSizeChange={setSize}
            loading={q.isFetching}
          />
        }
      >
        <Select
          aria-label="审批状态"
          className="w-36"
          value={tab}
          onChange={(e) => setFilters({ ...filters, status: e.target.value === 'all' ? 'all' : '' })}
        >
          <option value="pending">待批准</option>
          <option value="all">全部</option>
        </Select>
        {taskId && <ScopeChip scope={{ kind: 'task', id: taskId }} onClear={() => setFilters({ ...filters, task: '' })} />}
        {tab === 'pending' && actionable.length > 0 && (
          <>
            <label className="flex cursor-pointer items-center gap-2 text-xs text-text-secondary">
              <input
                type="checkbox"
                className={CHECKBOX_CLASS}
                checked={allChecked}
                ref={(el) => {
                  if (el) el.indeterminate = selected.length > 0 && !allChecked
                }}
                onChange={(e) => setChecked(new Set(e.target.checked ? actionable.map((a) => a.id) : []))}
              />
              {selected.length > 0 ? `已选 ${selected.length} 条` : '全选'}
            </label>
            <BatchApprove approvals={selected} onDone={() => setChecked(new Set())} />
          </>
        )}
      </FilterBar>
      {/* 内容列限宽、靠左（与页头、筛选栏同一条左缘）；加载、出错、空态直接占满滚动区，在整页里居中 */}
      <div role="region" aria-label="审批列表" tabIndex={0} className="min-h-0 flex-1 overflow-y-auto">
        {q.isLoading ? (
          <LoadingState />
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
          <div className="flex max-w-4xl flex-col gap-3 px-6 py-4">
            {items.map((a) => (
              <ApprovalRow
                key={a.id}
                approval={a}
                selectable={tab === 'pending'}
                checked={checked.has(a.id)}
                onCheck={(on) => toggle(a.id, on)}
              />
            ))}
          </div>
        )}
      </div>
    </div>
  )
}
