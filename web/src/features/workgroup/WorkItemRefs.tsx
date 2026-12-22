import { Link } from 'react-router-dom'
import type { RoundSubject, WorkItemRef } from '@/api/types'
import { kindProfile } from '@/features/exploration/kindTheme'
import { graphNodePath, workItemKindLabel } from './workItem'

// 一枚芯片：类别（图标与文字同色，与探索图上这类节点同一个颜色）+ 主文本。它是通向图上那个节点的链接。
const chipClass =
  'inline-flex max-w-full items-center gap-1.5 rounded-md border border-border bg-surface px-2 py-0.5 text-xs text-text-secondary transition-colors hover:border-accent hover:text-accent'

function WorkItemChip({ kind, title, to }: { kind: string; title: string; to: string }) {
  // 假设在图上是观察节点，图标与颜色跟观察走，名字写「假设」
  const profile = kindProfile(kind === 'hypothesis' ? 'observation' : kind)
  const Icon = profile.icon
  return (
    <Link to={to} className={chipClass} title={`在探索图中打开：${title}`}>
      <Icon aria-hidden className="h-3 w-3 flex-shrink-0" style={{ color: profile.accent }} />
      <span className="flex-shrink-0" style={{ color: profile.accent }}>{workItemKindLabel(kind)}</span>
      <span className="truncate">{title}</span>
    </Link>
  )
}

/** 一条消息引用的工作项：一枚芯片一个。引用是追溯线索，正文仍然自包含，所以排在正文之后。 */
export function WorkItemRefChips({ refs, conversationId }: { refs?: WorkItemRef[]; conversationId: string }) {
  if (!refs?.length) return null
  return (
    <div aria-label="引用的工作项" className="mt-2 flex flex-wrap gap-1.5">
      {refs.map((ref) => (
        <WorkItemChip
          key={ref.node_id}
          kind={ref.kind}
          title={ref.title || '（无标题）'}
          to={graphNodePath({ kind: 'conversation', id: conversationId }, ref.node_id)}
        />
      ))}
    </div>
  )
}

/** 一轮结论归属的工作项：执行者的一轮属于它在做的动作，评估者的一轮属于它在验证的假设。 */
export function RoundSubjectChip({ subject, conversationId }: { subject?: RoundSubject; conversationId: string }) {
  if (!subject?.id) return null
  return (
    <WorkItemChip
      kind={subject.kind}
      title={subject.title || '查看这一轮在做的事'}
      to={graphNodePath({ kind: 'conversation', id: conversationId }, subject.id)}
    />
  )
}
