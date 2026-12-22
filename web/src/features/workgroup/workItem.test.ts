import { describe, expect, it } from 'vitest'
import type { GraphNode } from '@/api/explorationgraph'
import { filterNodes, graphNodePath, pickableNodes, workItemKindLabel } from './workItem'

function node(over: Partial<GraphNode>): GraphNode {
  return {
    id: 'n', task_id: 't', kind: 'action', content: {}, source_type: 'planner',
    created_at: '2026-12-20T00:00:00Z', updated_at: '2026-12-20T00:00:00Z',
    ...over,
  } as GraphNode
}

describe('消息与工作项的关联', () => {
  it('图上一个节点的落点：范围按对话或任务，打开的节点是 ?selected=', () => {
    expect(graphNodePath({ kind: 'conversation', id: 'c1' }, 'a/b')).toBe('/exploration-graph?conversation=c1&selected=a%2Fb')
    expect(graphNodePath({ kind: 'task', id: 't1' }, 'n1')).toBe('/exploration-graph?task=t1&selected=n1')
  })

  it('类别名与探索图同一个词表；带验证状态的观察按假设叫', () => {
    expect(workItemKindLabel('action')).toBe('动作')
    expect(workItemKindLabel('result')).toBe('结果')
    expect(workItemKindLabel('hypothesis')).toBe('假设')
  })

  it('引用选择器列的是有主文本的节点，最新的在前；一行带上它的处境', () => {
    const listed = pickableNodes([
      node({ id: 'old', content: { instruction: '核对订单导出' }, state: 'completed', created_at: '2026-12-20T01:00:00Z' }),
      node({ id: 'new', kind: 'result', content: { statement: '导出接口未校验权限' }, class_name: '越权', created_at: '2026-12-20T03:00:00Z' }),
      node({ id: 'hyp', kind: 'observation', content: { statement: '导出接口能被普通用户调用', category: 'hypothesis' }, verification_status: 'confirmed', created_at: '2026-12-20T02:00:00Z' }),
      node({ id: 'fact', kind: 'observation', content: { statement: '登录后能访问导出页', category: 'access' }, created_at: '2026-12-20T02:30:00Z' }),
      node({ id: 'blank', content: {} }),
    ])
    expect(listed.map((n) => [n.id, n.kind, n.note])).toEqual([
      ['new', 'result', '越权'],
      ['fact', 'observation', ''],
      ['hyp', 'hypothesis', '已坐实'],
      ['old', 'action', '已完成'],
    ])
  })

  it('按标题筛，不分大小写；关键词只有空白时全列', () => {
    const nodes = [{ title: '导出订单' }, { title: 'Export report' }]
    expect(filterNodes(nodes, '  ')).toHaveLength(2)
    expect(filterNodes(nodes, '导出')).toEqual([{ title: '导出订单' }])
    expect(filterNodes(nodes, 'export')).toEqual([{ title: 'Export report' }])
  })
})
