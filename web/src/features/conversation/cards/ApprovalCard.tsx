import { Stamp } from 'lucide-react'
import { errorText } from '@/api/client'
import type { Message } from '@/api/types'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { ApprovalPanel, REQUESTER_LABEL } from '@/features/governance/ApprovalPanel'
import { useApproval } from '@/features/governance/useGovernanceQueries'

// ApprovalCard 是智能体发起的一次审批（kind=approval；执行者申请，或评估者复现前替假设补上）：时间线消息只引用审批 ID，状态（待批准 /
// 已批准 / 已驳回 / 已收回）按 ID 现取——消息写入后不改，人的决定另以回执记下。待批准时就地批准或
// 驳回，与「审批」页是同一个操作。
export function ApprovalCard({ msg }: { msg: Message }) {
  const id = typeof msg.metadata?.approval_id === 'string' ? msg.metadata.approval_id : undefined
  const q = useApproval(id)
  return (
    <div className="pb-6 pl-10" data-card="approval">
      <div className="max-w-3xl rounded-xl border border-status-warning/40 bg-surface px-4 py-3">
        <p className="mb-2 inline-flex items-center gap-1.5 text-xs font-medium text-status-warning">
          <Stamp className="h-3.5 w-3.5" aria-hidden />
          {REQUESTER_LABEL[q.data?.requested_by ?? 'executor']}
        </p>
        {q.isLoading ? (
          <LoadingState className="py-4" />
        ) : q.isError || !q.data ? (
          <ErrorState message={errorText(q.error, '读取审批失败')} onRetry={() => void q.refetch()} />
        ) : (
          <ApprovalPanel approval={q.data} />
        )}
      </div>
    </div>
  )
}
