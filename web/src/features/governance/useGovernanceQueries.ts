import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  batchApprovalRules,
  countPendingApprovals,
  createApprovalRule,
  createConstraint,
  decideApproval,
  deleteApprovalRule,
  deleteConstraint,
  getApproval,
  getApprovalCatalog,
  listApprovalRules,
  listApprovals,
  listConstraints,
  restoreApprovalRule,
  updateApprovalRule,
  updateBatchConstraints,
  updateConstraint,
  type ApprovalQuery,
  type ApprovalRuleDraft,
  type RuleBatchAction,
} from '@/api/governance'

// 约束与人工审批的数据层。审批的决定会改动任务（停驻的任务被唤醒）、探索图与对话时间线，
// 决定之后连同它们一起刷新。

const CONSTRAINTS_KEY = ['constraints'] as const
const APPROVAL_RULES_KEY = ['approval-rules'] as const
export const APPROVALS_KEY = ['approvals'] as const

/** 待批准数的轮询间隔：导航角标与桌面通知据此更新（没有全局推送）。 */
export const PENDING_POLL_MS = 15_000

export function useConstraints() {
  return useQuery({ queryKey: CONSTRAINTS_KEY, queryFn: listConstraints })
}

export function useApprovalRules() {
  return useQuery({ queryKey: APPROVAL_RULES_KEY, queryFn: listApprovalRules })
}

/** 规则能写的工具与参数：随程序固定，取一次即可。 */
export function useApprovalCatalog() {
  return useQuery({ queryKey: [...APPROVAL_RULES_KEY, 'catalog'], queryFn: getApprovalCatalog, staleTime: Infinity })
}

// keepPreviousData 让翻页与切换页签时旧数据先留屏，不必整列闪骨架。
export function useApprovals(q: ApprovalQuery) {
  return useQuery({
    queryKey: [...APPROVALS_KEY, 'list', q],
    queryFn: () => listApprovals(q),
    placeholderData: keepPreviousData,
    refetchInterval: PENDING_POLL_MS,
  })
}

// 标签页退到后台时照常轮询：桌面通知正是等人离开控制台时才用得上，而查询库缺省在后台不轮询
// （在后台拿不到新的数，通知永远不弹）。
export function usePendingApprovalCount() {
  return useQuery({
    queryKey: [...APPROVALS_KEY, 'count'],
    queryFn: countPendingApprovals,
    refetchInterval: PENDING_POLL_MS,
    refetchIntervalInBackground: true,
  })
}

/** 一次审批的详情：时间线卡片与探索图详情按 ID 现取（状态会变，消息写入后不改）。 */
export function useApproval(id: string | undefined) {
  return useQuery({
    queryKey: [...APPROVALS_KEY, 'item', id],
    queryFn: () => getApproval(id as string),
    enabled: !!id,
    refetchInterval: (q) => (q.state.data?.status === 'pending' ? PENDING_POLL_MS : false),
  })
}

export function useSaveConstraint() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ id, body, enabled }: { id?: string; body: string; enabled: boolean }) =>
      id ? updateConstraint(id, body, enabled) : createConstraint(body, enabled),
    onSettled: () => qc.invalidateQueries({ queryKey: CONSTRAINTS_KEY }),
  })
}

export function useDeleteConstraint() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => deleteConstraint(id),
    onSettled: () => qc.invalidateQueries({ queryKey: CONSTRAINTS_KEY }),
  })
}

export function useSaveApprovalRule() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ id, draft }: { id?: string; draft: ApprovalRuleDraft }) =>
      id ? updateApprovalRule(id, draft) : createApprovalRule(draft),
    onSettled: () => qc.invalidateQueries({ queryKey: APPROVAL_RULES_KEY }),
  })
}

export function useDeleteApprovalRule() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => deleteApprovalRule(id),
    onSettled: () => qc.invalidateQueries({ queryKey: APPROVAL_RULES_KEY }),
  })
}

export function useBatchApprovalRules() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ ids, action }: { ids: string[]; action: RuleBatchAction }) => batchApprovalRules(ids, action),
    onSettled: () => qc.invalidateQueries({ queryKey: APPROVAL_RULES_KEY }),
  })
}

export function useRestoreApprovalRule() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string) => restoreApprovalRule(id),
    onSettled: () => qc.invalidateQueries({ queryKey: APPROVAL_RULES_KEY }),
  })
}

// 一次决定落定之后要刷新的查询：审批本身（收件箱、角标、时间线卡片、探索图节点上的留痕），连同
// 它改动的东西——任务（停驻的任务被唤醒）、对话列表与时间线、探索图、概览。逐条批准与批准所选
// 都走这一个 mutation，刷新的范围只有这一处。连动作一起否决（vetoAction，只对执行者的申请成立）也走它。
export function useDecideApproval() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ id, decision, note, vetoAction }: { id: string; decision: 'approve' | 'reject'; note: string; vetoAction: boolean }) =>
      decideApproval(id, decision, note, vetoAction),
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: APPROVALS_KEY })
      void qc.invalidateQueries({ queryKey: ['tasks'] })
      void qc.invalidateQueries({ queryKey: ['conversations'] })
      void qc.invalidateQueries({ queryKey: ['exploration'] })
      void qc.invalidateQueries({ queryKey: ['overview'] })
    },
  })
}

export function useUpdateBatchConstraints() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ assignmentId, constraints }: { assignmentId: string; constraints: string }) =>
      updateBatchConstraints(assignmentId, constraints),
    onSettled: () => qc.invalidateQueries({ queryKey: ['tasks'] }),
  })
}
