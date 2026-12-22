/**
 * 消息与工作项的关联：人发的消息可以引用探索图上的节点（工作记录与正式结果），智能体一轮的结论
 * 归属它在做的那件事。两种关联在时间线上都落成「点开到图上的那个节点」的链接。
 */
import type { GraphNode } from '@/api/explorationgraph'
import { kindProfile, nodeTitle, stateMeta, verificationLabel } from '@/features/exploration/kindTheme'
import { scopeQuery, type Scope } from '@/features/relations/scope'

/** 探索图上一个节点的落点：范围按对话或任务限定，打开的节点是 ?selected=。 */
export function graphNodePath(scope: Scope, nodeId: string): string {
  return `/exploration-graph?${scopeQuery(scope)}&selected=${encodeURIComponent(nodeId)}`
}

/** 工作项的类别名，与探索图同一个词表；结论归属里的「假设」是图上带验证状态的观察。 */
export function workItemKindLabel(kind: string): string {
  return kind === 'hypothesis' ? '假设' : kindProfile(kind).label
}

/** 一条消息最多引用的工作项数，与服务端同一个上限。 */
export const MAX_REFS = 10

export interface PickableNode {
  id: string
  kind: string
  title: string
  /** 类别名后面的处境：动作与目标的状态、假设的验证状态、结果的类别 */
  note: string
}

/** 选择器一行里的处境：状态与类别里有的那些，用间隔点连成一句；都没有为空。 */
export function nodeNote(node: GraphNode): string {
  const parts: string[] = []
  const state = stateMeta(node.state)
  if (state) parts.push(state.label)
  const verification = verificationLabel(node)
  if (node.kind === 'observation' && verification) parts.push(verification)
  if (node.kind === 'result' && node.class_name) parts.push(node.class_name)
  return parts.join(' · ')
}

/**
 * 引用选择器里列出的工作项：最新的在前，没有主文本的节点不列（认不出是哪一件事）。
 * 标题与探索图卡片同一个取法；带验证状态的观察是假设，按假设列。
 */
export function pickableNodes(nodes: readonly GraphNode[]): PickableNode[] {
  const sorted = [...nodes].sort((a, b) => (a.created_at < b.created_at ? 1 : a.created_at > b.created_at ? -1 : 0))
  const out: PickableNode[] = []
  for (const node of sorted) {
    const title = nodeTitle(node).trim()
    if (!title) continue
    const hypothesis = node.kind === 'observation' && !!node.verification_status
    out.push({ id: node.id, kind: hypothesis ? 'hypothesis' : node.kind, title, note: nodeNote(node) })
  }
  return out
}

/** 按标题筛（不分大小写）；关键词只有空白时全列。 */
export function filterNodes<T extends { title: string }>(nodes: readonly T[], keyword: string): T[] {
  const needle = keyword.trim().toLowerCase()
  return needle ? nodes.filter((n) => n.title.toLowerCase().includes(needle)) : [...nodes]
}
