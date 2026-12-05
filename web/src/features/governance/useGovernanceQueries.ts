import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  countPendingApprovals,
  createApprovalRule,
  createConstraint,
  decideApproval,
  deleteApprovalRule,
  deleteConstraint,
  getApproval,
  listApprovalRules,
  listApprovals,
  listConstraints,
  updateApprovalRule,
  updateBatchConstraints,
  updateConstraint,
  type ApprovalQuery,
  type ApprovalRuleDraft,
} from '@/api/governance'

// 约束与人工审批的数据层。审批的决定会改动任务（停驻的任务被唤醒）、探索图与对话时间线，
// 决定之后连同它们一起刷新。

export const CONSTRAINTS_KEY = ['constraints'] as const
export const APPROVAL_RULES_KEY = ['approval-rules'] as const
export const APPROVALS_KEY = ['approvals'] as const

/** 待处理审批数的轮询间隔：导航角标与桌面通知据此更新（没有全局推送）。 */
const PENDING_POLL_MS = 15_000

export function useConstraints() {
  return useQuery({ queryKey: CONSTRAINTS_KEY, queryFn: listConstraints })
}

export function useApprovalRules() {
  return useQuery({ queryKey: APPROVAL_RULES_KEY, queryFn: listApprovalRules })
}

export function useApprovals(q: ApprovalQuery) {
  return useQuery({ queryKey: [...APPROVALS_KEY, 'list', q], queryFn: () => listApprovals(q), refetchInterval: PENDING_POLL_MS })
}

export function usePendingApprovalCount() {
  return useQuery({ queryKey: [...APPROVALS_KEY, 'count'], queryFn: countPendingApprovals, refetchInterval: PENDING_POLL_MS })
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

export function useDecideApproval() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: ({ id, decision, note }: { id: string; decision: 'approve' | 'reject'; note: string }) =>
      decideApproval(id, decision, note),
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
