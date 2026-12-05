import { useState } from 'react'
import { errorText } from '@/api/client'
import { decideApproval, type ApprovalItem } from '@/api/governance'
import { PageHeader } from '@/components/PageHeader'
import { FilterBar } from '@/components/FilterBar'
import { Button } from '@/components/ui/Button'
import { EmptyState } from '@/components/ui/EmptyState'
import { ErrorState } from '@/components/ui/ErrorState'
import { FormDialog } from '@/components/ui/FormDialog'
import { LoadingState } from '@/components/ui/LoadingState'
import { PaginationToolbar } from '@/components/ui/PaginationToolbar'
import { Switch } from '@/components/ui/Switch'
import { Select } from '@/components/ui/Select'
import { TEXTAREA_CLASS } from '@/components/ui/control'
import { toast } from '@/components/ui/toast'
import { useQueryClient } from '@tanstack/react-query'
import { ApprovalPanel, isActionable } from '@/features/governance/ApprovalPanel'
import { useApprovalNotificationsEnabled } from '@/features/governance/approvalNotifications'
import { APPROVALS_KEY, useApprovals } from '@/features/governance/useGovernanceQueries'

// 「审批」页（/approvals）：执行者按审批规则发起的申请汇总在这里，跨任务处理。待处理的可以
// 逐条批准 / 驳回，也可以勾选后一并批准；「全部」按时间列出处理过的与已收回的。

export function ApprovalsPage() {
  const [tab, setTab] = useState<'pending' | 'all'>('pending')
  const [page, setPage] = useState(1)
  const [size, setSize] = useState(50)
  const q = useApprovals({ status: tab, limit: size, offset: (page - 1) * size })
  const items = q.data?.approvals ?? []
  const total = q.data?.total ?? 0
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const notifications = useApprovalNotificationsEnabled()

  const switchTab = (next: 'pending' | 'all') => {
    setTab(next)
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
        canReset={tab !== 'pending'}
        onReset={() => switchTab('pending')}
        trailing={
          tab === 'all' && (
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
          )
        }
      >
        <Select
          aria-label="审批状态"
          className="w-36"
          value={tab}
          onChange={(e) => switchTab(e.target.value === 'all' ? 'all' : 'pending')}
        >
          <option value="pending">待处理</option>
          <option value="all">全部</option>
        </Select>
        {tab === 'pending' && actionable.length > 0 && (
          <BatchApprove ids={[...selected].filter((id) => actionable.some((a) => a.id === id))} onDone={() => setSelected(new Set())} />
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
              noun={tab === 'pending' ? '待处理的审批' : '审批'}
              hint="执行者遇到审批规则所指的操作时会在这里申请批准。规则在「审批规则」页定义。"
            />
          ) : (
            items.map((a) => <ApprovalRow key={a.id} approval={a} checked={selected.has(a.id)} onCheck={(on) => toggle(a.id, on)} />)
          )}
        </div>
      </div>
    </div>
  )
}

function ApprovalRow({ approval: a, checked, onCheck }: { approval: ApprovalItem; checked: boolean; onCheck: (on: boolean) => void }) {
  return (
    <article aria-label={`审批 ${a.rule_code}`} className="flex gap-3 rounded-lg border border-border bg-surface px-4 py-3">
      {isActionable(a) && (
        <input
          type="checkbox"
          className="mt-1 h-4 w-4 flex-shrink-0 accent-[var(--accent)]"
          aria-label="选中这条审批"
          checked={checked}
          onChange={(e) => onCheck(e.target.checked)}
        />
      )}
      <ApprovalPanel approval={a} showTask className="min-w-0 flex-1" />
    </article>
  )
}

/** 批准所选：逐条提交，同一条批注交给每一个执行者。 */
function BatchApprove({ ids, onDone }: { ids: string[]; onDone: () => void }) {
  const qc = useQueryClient()
  const [open, setOpen] = useState(false)
  const [note, setNote] = useState('')
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<string>()
  const submit = async () => {
    setPending(true)
    setError(undefined)
    let failed = 0
    for (const id of ids) {
      try {
        await decideApproval(id, 'approve', note.trim())
      } catch {
        failed++
      }
    }
    setPending(false)
    void qc.invalidateQueries({ queryKey: APPROVALS_KEY })
    void qc.invalidateQueries({ queryKey: ['tasks'] })
    void qc.invalidateQueries({ queryKey: ['conversations'] })
    void qc.invalidateQueries({ queryKey: ['exploration'] })
    if (failed > 0) {
      setError(`${failed} 条没能批准（可能已被处理或已收回），其余已批准`)
      return
    }
    toast.success(`已批准 ${ids.length} 条`)
    setOpen(false)
    setNote('')
    onDone()
  }
  return (
    <>
      <Button size="sm" variant="ghost" disabled={ids.length === 0} onClick={() => setOpen(true)}>
        批准所选{ids.length > 0 ? `（${ids.length}）` : ''}
      </Button>
      <FormDialog
        open={open}
        onOpenChange={(next) => !next && setOpen(false)}
        title={`批准 ${ids.length} 条审批`}
        description="每一条都按申请原样执行或进入验证；批注交给每一个执行者。"
        submitLabel="确认批准"
        canSubmit={ids.length > 0}
        pending={pending}
        error={error}
        onSubmit={() => void submit()}
      >
        <label className="flex flex-col gap-1.5 text-xs font-medium text-text-secondary">
          批注（可空）
          <textarea className={TEXTAREA_CLASS} rows={3} maxLength={1000} value={note} onChange={(e) => setNote(e.target.value)} />
        </label>
      </FormDialog>
    </>
  )
}
