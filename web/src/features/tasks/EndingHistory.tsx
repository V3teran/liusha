import { useState } from 'react'
import { errorText } from '@/api/client'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { fullTime } from '@/lib/format'
import { endingLabel } from '@/lib/taskEnding'
import { SettlementDetails } from './SettlementDetails'
import { useTaskEndings } from './useTaskQueries'

interface EndingHistoryProps {
  taskId: string
  endingId?: string
}

// 历史消息只认它自己的结束编号。不能拿最新结算补旧消息的缺口。
function EndingRecords({ taskId, endingId }: EndingHistoryProps) {
  const { data, error, refetch } = useTaskEndings(taskId)
  if (error) return <ErrorState message={errorText(error, '结束记录读取失败')} onRetry={() => void refetch()} />
  if (!data) return <LoadingState />
  const records = data.filter((r) => r.task_id === taskId && (!endingId || r.ending_id === endingId))
  if (!records.length) return <p>{endingId ? '未找到当次结束记录' : '暂无结束记录'}</p>
  return (
    <ol className="divide-y divide-border-subtle">
      {records.map((record) => (
        <li key={record.ending_id} className="space-y-1.5 py-2 wrap-anywhere">
          <p className="font-medium text-text">
            {endingLabel(record.ending)} · <time dateTime={record.ended_at}>{fullTime(record.ended_at)}</time>
          </p>
          {record.ending_note && <p className="whitespace-pre-wrap">{record.ending_note}</p>}
          <p>{record.ending !== 'converged' ? '收尾复核：不适用' : record.wrap_up_objection == null
            ? '收尾意见未记录' : record.wrap_up_objection ? `监察者不同意收尾：${record.wrap_up_objection}` : '收尾无保留异议'}</p>
          <SettlementDetails outstanding={record.outstanding} disputed={record.disputed} historical />
        </li>
      ))}
    </ol>
  )
}

export function EndingHistory({ taskId, endingId }: EndingHistoryProps) {
  const [open, setOpen] = useState(false)
  return (
    <div className="min-w-0 text-xs text-text-secondary">
      <button type="button" aria-expanded={open} onClick={() => setOpen(!open)} className="text-accent hover:underline">
        {endingId ? '查看当次结束记录' : '历次结束记录'}
      </button>
      {open && <div className="mt-1 text-left"><EndingRecords taskId={taskId} endingId={endingId} /></div>}
    </div>
  )
}
