import { errorText } from '@/api/client'
import type { SettlementItem } from '@/api/explorationgraph'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { DIRECTION_CLOSURE_META, LEAD_CLOSURE_META } from '@/features/exploration/kindTheme'
import { useTaskSettlement } from './useTaskQueries'

// 任务的结算：图上每一件进过账的事各自落到了哪里，还有哪些没有交代。停下来不等于做完了——
// 任务结束时还开着的线索、方向与没落定的假设、动作在这里一件件列出来；监察者看过规划者的回应
// 仍不同意的关闭也逐条列出，交给人判断。

const OUTSTANDING_GROUPS: { key: keyof SettlementOutstanding; label: string }[] = [
  { key: 'leads', label: '线索' },
  { key: 'directions', label: '方向' },
  { key: 'hypotheses', label: '待验证的假设' },
  { key: 'actions', label: '没做完的动作' },
]

type SettlementOutstanding = { leads: SettlementItem[]; directions: SettlementItem[]; hypotheses: SettlementItem[]; actions: SettlementItem[] }

/** 「类别 N」的一行：按次数从多到少，没有就不渲染。 */
function tally(counts: Record<string, number> | null, labels: Record<string, string>): string {
  if (!counts) return ''
  return Object.entries(counts)
    .sort((a, b) => b[1] - a[1])
    .map(([kind, n]) => `${labels[kind] ?? kind} ${n}`)
    .join(' · ')
}

/** 任务的结算面板：任务进行中 10 秒刷新一次（此刻的账），结束后静态。 */
export function TaskSettlement({ taskId, live }: { taskId: string; live: boolean }) {
  const { data, error, refetch } = useTaskSettlement(taskId, live)
  if (!data && error) {
    return <ErrorState title="结算读取失败" message={errorText(error, '读取失败')} onRetry={() => void refetch()} className="py-4" />
  }
  if (!data) return <LoadingState className="justify-start px-0 py-2 text-xs" />

  const outstanding = OUTSTANDING_GROUPS.map((g) => ({ ...g, items: data.outstanding[g.key] })).filter((g) => g.items.length > 0)
  const leads = tally(data.closed_leads, LEAD_CLOSURE_META)
  const directions = tally(data.closed_directions, DIRECTION_CLOSURE_META)
  return (
    <div className="flex flex-col gap-1.5 text-xs">
      {directions && <div className="text-text-secondary">已关闭的方向：{directions}</div>}
      {leads && <div className="text-text-secondary">已关闭的线索：{leads}</div>}
      {data.disputed.length > 0 && (
        <div>
          <div className="text-status-warning">监察者有异议的关闭（{data.disputed.length}）</div>
          <ul className="mt-0.5 flex flex-col gap-0.5 pl-3">
            {data.disputed.map((d) => (
              <li key={d.id} className="list-disc break-words text-text">
                <p className="line-clamp-2" title={d.statement}>
                  {d.statement || d.id}
                </p>
                <p className="line-clamp-3 text-text-secondary" title={d.reason}>
                  规划者（{(d.kind && (LEAD_CLOSURE_META[d.kind] ?? DIRECTION_CLOSURE_META[d.kind])) ?? d.kind}）：{d.reason}
                </p>
                <p className="text-text-secondary">监察者：{d.objection}</p>
              </li>
            ))}
          </ul>
        </div>
      )}
      {outstanding.length === 0 ? (
        <div className="text-text-secondary">没有遗留：每一件进过账的事都有了结局</div>
      ) : (
        outstanding.map((g) => (
          <div key={g.key}>
            <div className="text-status-warning">
              {live ? '还开着的' : '遗留的'}
              {g.label}（{g.items.length}）
            </div>
            <ul className="mt-0.5 flex flex-col gap-0.5 pl-3">
              {g.items.map((item) => (
                <li key={item.id} className="list-disc break-words text-text">
                  {item.statement || item.id}
                </li>
              ))}
            </ul>
          </div>
        ))
      )}
    </div>
  )
}
