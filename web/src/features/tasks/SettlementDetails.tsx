import type { Settlement, SettlementItem } from '@/api/explorationgraph'
import { DIRECTION_CLOSURE_META, LEAD_CLOSURE_META } from '@/features/exploration/kindTheme'

const OUTSTANDING_GROUPS: { key: keyof Settlement['outstanding']; label: string }[] = [
  { key: 'leads', label: '线索' },
  { key: 'directions', label: '方向' },
  { key: 'hypotheses', label: '待验证的假设' },
  { key: 'actions', label: '没做完的动作' },
]

interface SettlementDetailsProps {
  disputed: SettlementItem[] | null
  outstanding: Settlement['outstanding'] | null
  live?: boolean
  historical?: boolean
}

export function SettlementDetails({ disputed, outstanding, live, historical }: SettlementDetailsProps) {
  const groups = outstanding && OUTSTANDING_GROUPS.map((g) => ({ ...g, items: outstanding[g.key] })).filter((g) => g.items.length > 0)
  return (
    <div className="flex flex-col gap-1.5 text-xs">
      {!disputed ? <p>关闭异议未记录</p> : disputed.length === 0 ? historical && <p>无关闭异议</p> : (
        <div>
          <div className="text-status-warning">监察者有异议的关闭（{disputed.length}）</div>
          <ul className="mt-0.5 flex flex-col gap-0.5 pl-3">
            {disputed.map((d) => (
              <li key={d.id} className="list-disc break-words text-text">
                <p className="wrap-anywhere">
                  {d.statement || d.id}
                </p>
                <p className="wrap-anywhere text-text-secondary">
                  规划者（{(d.kind && (LEAD_CLOSURE_META[d.kind] ?? DIRECTION_CLOSURE_META[d.kind])) ?? d.kind}）：{d.reason}
                </p>
                <p className="text-text-secondary">监察者：{d.objection}</p>
              </li>
            ))}
          </ul>
        </div>
      )}
      {!groups ? <p>未结事项未记录</p> : groups.length === 0 ? (
        <div className="text-text-secondary">无未结事项</div>
      ) : (
        groups.map((g) => (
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
