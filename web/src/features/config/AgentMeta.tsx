import type { AgentListItem } from '@/api/types'
import { groupMeta } from '@/features/model/roles'

// 名单字段的规模：含「*」即全部（含以后新增），否则为成员数。
function listSize(list: string[]): string {
  return list.includes('*') ? '全部' : String(list.length)
}

// AgentMeta 是智能体卡片底部的配置概要：推理档位、可用工具与技能规模、每轮最多步数——
// 不打开抽屉就能横向比较四个智能体的装配差异。
export function AgentMeta({ agent }: { agent: AgentListItem }) {
  const items: [string, string][] = [
    ['档位', groupMeta(agent.complexity || 'medium').label],
    ['内部工具', listSize(agent.function_tools)],
    ['外部工具', listSize(agent.cli_tools)],
    ['技能', listSize(agent.skills)],
    ['每轮步数', agent.max_iterations > 0 ? `至多 ${agent.max_iterations}` : '不限'],
  ]
  return (
    <dl className="flex flex-wrap gap-x-4 gap-y-1 text-xs">
      {items.map(([k, v]) => (
        <div key={k} className="flex items-baseline gap-1.5">
          <dt className="text-text-tertiary">{k}</dt>
          <dd className="font-medium tabular-nums text-text">{v}</dd>
        </div>
      ))}
    </dl>
  )
}
