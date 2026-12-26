import { ArrowUpRight } from 'lucide-react'
import { Link } from 'react-router-dom'
import type { GraphNode } from '@/api/explorationgraph'
import { fullTime } from '@/lib/format'
import { correctionText, nodeTitle } from './kindTheme'

/** 节点详情和任务清单共用一份批注；即使依据后来也被更正，仍展示当时直接引用的节点。 */
export function FactCorrectionRecord({
  node,
  corrector,
  onSelectNode,
  nodeHref,
  reverse = false,
}: {
  node: GraphNode
  corrector?: GraphNode
  onSelectNode?: (id: string) => void
  /** 从任务清单跳到图上；图内则由详情面板就地选中。 */
  nodeHref?: (id: string) => string
  /** 当前打开的是依据节点，只需要跳回原文。 */
  reverse?: boolean
}) {
  const correction = node.fact_corrected
  if (!correction) return null
  const basis = corrector?.id === correction.by_observation ? corrector : undefined
  const reference = (target: GraphNode, label: string) => {
    const text = `${label}：${nodeTitle(target) || target.id}`
    const className = 'flex w-full items-start gap-1.5 text-left underline-offset-2 hover:text-accent hover:underline'
    const content = (
      <>
        <span className="min-w-0 flex-1">{text}</span>
        <ArrowUpRight aria-hidden className="h-3.5 w-3.5 shrink-0" />
      </>
    )
    if (nodeHref) return <Link className={className} to={nodeHref(target.id)}>{content}</Link>
    if (onSelectNode) return <button type="button" className={className} onClick={() => onSelectNode(target.id)}>{content}</button>
    return <div>{text}</div>
  }
  return (
    <div className="space-y-1 whitespace-pre-wrap wrap-anywhere text-xs leading-relaxed text-text-secondary">
      <div className="tabular-nums text-text-tertiary">更正记录时间：{fullTime(correction.at) || '未记录'}</div>
      {(nodeHref || reverse) && reference(node, '原文')}
      <div>已被更正：{correctionText(node) || '未记录理由'}</div>
      {!reverse && (basis ? reference(basis, '更正依据') : <div>更正依据：{correction.by_observation}（当前不可用）</div>)}
    </div>
  )
}
