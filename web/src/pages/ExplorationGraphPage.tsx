import { PageHeader } from '@/components/PageHeader'
import { useEffect, useMemo, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { EmptyState } from '@/components/ui/EmptyState'
import { useLatestTaskId, useTaskGraph, useTaskVerifications } from '@/features/exploration/useExplorationQueries'
import { useTaskDetail } from '@/features/tasks/useTaskQueries'
import {
  applyFocus,
  buildFlowGraph,
  correctorOf,
  indexVerificationsByNode,
  leadClaims,
  leadStatusOf,
  owningDirection,
  sourceHypothesisOf,
  type GraphStats,
} from '@/features/exploration/layout'
import { leadMeta } from '@/features/exploration/kindTheme'
import { GraphCanvas } from '@/features/exploration/GraphCanvas'
import { Toolbar } from '@/features/exploration/Toolbar'
import { NodeDetailPanel } from '@/features/exploration/NodeDetailPanel'
import { useConversation } from '@/features/conversation/useConversationQueries'
import { scopeOf } from '@/features/relations/scope'
import { useScopeLabel } from '@/features/relations/useScopeLabel'
import { TaskJumpLinks } from '@/features/relations/TaskJumpLinks'
import { useSelectedParam } from '@/hooks/useSelectedParam'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { errorText } from '@/api/client'


const EMPTY_STATS: GraphStats = { total: 0, edgeCount: 0, byKind: {}, byState: {} }

/**
 * ExplorationGraphPage - 探索图可视化页面（薄组装层）。
 * 数据取数在 useExplorationQueries，图构建/布局/聚焦在 layout.ts，
 * 画布渲染在 GraphCanvas。探索图属于任务；范围以 URL 为单一事实源：?task= 是这个任务的图，
 * ?conversation= 是这个对话的图（从对话跳来，显示对话标题；图按对话所属的任务取）。
 * 打开的节点是 ?selected=（与列表页打开的条目同一套历史规则）：从发现跳来时即坐实它的结果节点，
 * 画布首屏对准它；换选任务清掉它。
 */
export function ExplorationGraphPage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const scope = scopeOf({ task: searchParams.get('task') ?? '', conversation: searchParams.get('conversation') ?? '' })
  const conversationQuery = useConversation(scope?.kind === 'conversation' ? scope.id : '')
  const taskId = scope?.kind === 'task' ? scope.id : (conversationQuery.data?.task_id ?? '')
  const scopeLabel = useScopeLabel(scope)
  // 仅挂载时缺范围才自动解析最新任务：用户清空选择后不应再抢跑回填
  const shouldResolveLatest = useRef(!scope).current

  const latestQuery = useLatestTaskId(shouldResolveLatest)
  useEffect(() => {
    const id = latestQuery.data
    if (!shouldResolveLatest || scope || !id) return
    setSearchParams(
      (prev) => {
        if (prev.get('task') || prev.get('conversation')) return prev
        const p = new URLSearchParams(prev)
        p.set('task', id)
        return p
      },
      { replace: true },
    )
  }, [latestQuery.data, scope, shouldResolveLatest, setSearchParams])

  // 任务在跑（active 且未暂停）时图与验证链每 10 秒同步跟进：新坐实的结果点开即看得到完整复现与评估理由
  const task = useTaskDetail(taskId || null).data
  const live = task?.status === 'active' && !task.paused
  const graphQuery = useTaskGraph(taskId, live)
  const verifQuery = useTaskVerifications(taskId, live)
  const graph = graphQuery.data

  // 节点 → 验证审计记录：假设节点直取最新记录，结果节点沿「假设 —generates→ 结果」回挂坐实记录，
  // 同时汇总被折叠为该结果佐证的再次确认次数。
  const { byNode: verificationsByNode, corroborationCounts } = useMemo(
    () => indexVerificationsByNode(graph, verifQuery.data?.verifications ?? []),
    [graph, verifQuery.data],
  )

  const [filterKind, setFilterKind] = useState('all')
  const [filterState, setFilterState] = useState('all')
  const [selectedNodeId, selectNode] = useSelectedParam()

  // 换选任务是一步导航：新增一条历史，后退回到原来的任务（进页自动定位最新任务才用 replace）；
  // 只留新任务，打开的节点属于原来的图，随之清掉
  const selectTask = (id: string) => setSearchParams(id ? { task: id } : {})

  const flow = useMemo(
    () =>
      graph ? buildFlowGraph(graph, filterKind, filterState, verificationsByNode) : { nodes: [], edges: [], stats: EMPTY_STATS },
    [graph, filterKind, filterState, verificationsByNode],
  )
  const view = useMemo(() => applyFocus(flow, selectedNodeId), [flow, selectedNodeId])

  const refresh = () => {
    if (!taskId) return
    void graphQuery.refetch()
    void verifQuery.refetch()
  }

  const resolvingLatest = shouldResolveLatest && !scope && latestQuery.isPending
  const loading = (scope?.kind === 'conversation' && conversationQuery.isPending) || (taskId !== '' && graphQuery.isPending)
  const failed = conversationQuery.isError ? conversationQuery.error : taskId !== '' && graphQuery.isError ? graphQuery.error : null
  const error = failed ? (errorText(failed, '加载失败')) : ''
  // 从普通会话进来：没有任务，也就没有探索图
  const chatOnly = scope?.kind === 'conversation' && conversationQuery.isSuccess && !taskId
  const hasGraph = (graph?.nodes.length ?? 0) > 0
  // 进页定位最新任务却一个任务都没有：是「暂无任务」，不是「未选择」
  const noTasks = !scope && shouldResolveLatest && latestQuery.isSuccess && !latestQuery.data
  const selectedNode = selectedNodeId ? graph?.nodes.find((n) => n.id === selectedNodeId) : undefined
  // 挂在派生目标下的动作：详情里写明它所属的方向；结果节点：回溯坐实它的来源假设
  const selectedDirection = useMemo(
    () => (graph && selectedNodeId ? owningDirection(graph, selectedNodeId) : undefined),
    [graph, selectedNodeId],
  )
  const claims = useMemo(() => (graph ? leadClaims(graph) : null), [graph])
  // 线索关没关与卡片同一口径（leadMeta）：规划层关闭的、与依据的事实被更正而随之关闭的都算
  const selectedLeadStatus =
    selectedNode?.lead && claims ? leadStatusOf(leadMeta(selectedNode)?.closed ?? false, selectedNode.id, claims) : undefined
  const selectedSourceHypothesis = useMemo(
    () => (graph && selectedNodeId ? sourceHypothesisOf(graph, selectedNodeId) : undefined),
    [graph, selectedNodeId],
  )
  // 反查只认直接引用，不沿推导边或多次更正的链条继续追溯。
  const correctedFacts = useMemo(
    () => selectedNodeId ? graph?.nodes.filter((n) => n.fact_corrected?.by_observation === selectedNodeId) : undefined,
    [graph, selectedNodeId],
  )
  // 被更正的事实：详情里给出更正它的那条
  const selectedCorrector = useMemo(
    () => (graph && selectedNodeId ? correctorOf(graph, selectedNodeId) : undefined),
    [graph, selectedNodeId],
  )

  return (
    <div className="flex h-full flex-col bg-background">
      <PageHeader title="探索图" />

      <Toolbar
        scopeId={scope?.id ?? ''}
        scopeLabel={scopeLabel}
        onTaskChange={selectTask}
        scopeJumps={
          taskId ? <TaskJumpLinks taskId={taskId} size="sm" targets={['task', 'conversation', 'findings', 'modelCall']} /> : null
        }
        disabled={loading}
        refreshing={graphQuery.isFetching}
        onRefresh={refresh}
        showFilters={hasGraph}
        filterKind={filterKind}
        onFilterKind={setFilterKind}
        filterState={filterState}
        onFilterState={setFilterState}
        stats={flow.stats}
      />

      {/* 画布区域 */}
      <div className="relative flex-1 bg-background">
        {resolvingLatest || loading ? (
          <LoadingState label={resolvingLatest ? '定位最新任务…' : '加载中…'} className="h-full" />
        ) : error ? (
          <ErrorState
            title={error}
            message={`${scope?.kind === 'conversation' ? '会话' : '任务'}不存在或已删除，请重新选择任务。`}
            className="h-full"
          />
        ) : chatOnly ? (
          <EmptyState kind="empty" noun="探索图" hint="这个会话没有关联任务，没有探索图。" className="h-full" />
        ) : taskId && !hasGraph ? (
          <EmptyState kind="empty" noun="探索图" hint="任务开始规划后，探索图会出现在这里。" className="h-full" />
        ) : noTasks ? (
          <EmptyState kind="empty" noun="任务" hint="在「任务」页新建任务后，可在这里查看它的探索图。" className="h-full" />
        ) : !taskId ? (
          <EmptyState kind="unselected" noun="任务" hint="选择一个任务，查看它的目标、动作与结论。" className="h-full" />
        ) : (
          <GraphCanvas
            nodes={view.nodes}
            edges={view.edges}
            resetKey={taskId}
            focusNodeId={selectedNode?.id ?? ''}
            onNodeClick={selectNode}
          />
        )}
        {selectedNode && (
          <NodeDetailPanel
            node={selectedNode}
            verification={verificationsByNode.get(selectedNode.id)}
            corroborationCount={corroborationCounts.get(selectedNode.id) ?? 0}
            sourceHypothesis={selectedSourceHypothesis}
            corrector={selectedCorrector}
            correctedFacts={correctedFacts}
            direction={selectedDirection}
            leadStatus={selectedLeadStatus}
            onSelectNode={selectNode}
            onClose={() => selectNode('')}
          />
        )}
      </div>
    </div>
  )
}
