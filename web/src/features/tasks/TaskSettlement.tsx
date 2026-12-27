import { errorText } from '@/api/client'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { DIRECTION_CLOSURE_META, LEAD_CLOSURE_META } from '@/features/exploration/kindTheme'
import { useTaskSettlement } from './useTaskQueries'
import { EndingHistory } from './EndingHistory'
import { SettlementDetails } from './SettlementDetails'

// 任务的结算：图上每一件进过账的事各自落到了哪里，还有哪些没有交代。停下来不等于做完了——
// 任务结束时还开着的线索、方向与没落定的假设、动作在这里一件件列出来；监察者看过规划者的回应
// 仍不同意的关闭也逐条列出，交给人判断。

/** 「类别 N」的一行：按次数从多到少，没有就不渲染。 */
function tally(counts: Record<string, number> | null, labels: Record<string, string>): string {
  if (!counts) return ''
  return Object.entries(counts)
    .sort((a, b) => b[1] - a[1])
    .map(([kind, n]) => `${labels[kind] ?? kind} ${n}`)
    .join(' · ')
}

/** 任务的结算面板：任务进行中 10 秒刷新一次（此刻的账），结束后静态。 */
interface TaskSettlementProps {
  taskId: string
  live: boolean
}

export function TaskSettlement({ taskId, live }: TaskSettlementProps) {
  return (
    <div className="space-y-2 text-xs">
      <CurrentSettlement taskId={taskId} live={live} />
      <EndingHistory key={`${taskId}-${live}`} taskId={taskId} />
    </div>
  )
}

function CurrentSettlement({ taskId, live }: TaskSettlementProps) {
  const { data, error, refetch } = useTaskSettlement(taskId, live)
  if (error) {
    return <ErrorState title="结算读取失败" message={errorText(error, '读取失败')} onRetry={() => void refetch()} className="py-4" />
  }
  if (!data) return <LoadingState className="justify-start px-0 py-2 text-xs" />

  const leads = tally(data.closed_leads, LEAD_CLOSURE_META)
  const directions = tally(data.closed_directions, DIRECTION_CLOSURE_META)
  return (
    <div className="flex flex-col gap-1.5 text-xs">
      {directions && <div className="text-text-secondary">已关闭的方向：{directions}</div>}
      {leads && <div className="text-text-secondary">已关闭的线索：{leads}</div>}
      <SettlementDetails disputed={data.disputed} outstanding={data.outstanding} live={live} />
    </div>
  )
}
