import { del, get, post, put } from './client'

// 约束与人工审批。
//
// 约束：工作必须守在什么边界内、要注意什么。通用约束对全部任务生效（「约束」页），批次约束是
// 新建任务时为这一批写的一段文字。四个智能体都遵守，监察者否决违反约束的动作。
// 审批规则：做哪类操作之前要先经人批准（「审批规则」页）。执行者只能引用适用于本任务的规则
// 申请批准，系统当场校验——没有规则就没有审批。
// 审批：执行者的一次申请，由人在「审批」收件箱、对话时间线或探索图上决定。

/** 一条通用约束。code 是永久编号（C1…），建立时分配、不复用。 */
export interface StandingConstraint {
  id: string
  code: string
  body: string
  enabled: boolean
  created_at: string
  updated_at: string
}

/** 一条审批规则。scenarios 为 null = 全部任务适用；code 是永久编号（H1…）。 */
export interface ApprovalRule {
  id: string
  code: string
  name: string
  condition: string
  scenarios: string[] | null
  enabled: boolean
  created_at: string
  updated_at: string
}

export interface ApprovalRuleDraft {
  name: string
  condition: string
  scenarios: string[] | null
  enabled: boolean
}

/** 审批审的东西：action 执行前的一次工具调用；claim 假设的复现配方。 */
export type ApprovalSubject = 'action' | 'claim'

/** 发起申请的智能体：executor 写下具体操作时申请；evaluator 复现之前核对配方，替执行者没申请的假设补上。 */
export type ApprovalRequester = 'executor' | 'evaluator'

/** 待批准 / 已批准 / 已驳回 / 已收回（节点已不在等批准：目标调整、方向关闭、任务结束……）。 */
export type ApprovalStatus = 'pending' | 'approved' | 'rejected' | 'withdrawn'

/** 一次审批申请及其决定（审批本身）。收件箱里连同所属任务与它审的东西见 ApprovalItem；探索图按节点带出它最近一次的审批。 */
export interface ApprovalRecord {
  id: string
  task_id: string
  node_id: string
  subject: ApprovalSubject
  requested_by: ApprovalRequester
  rule_code: string
  rule_name: string
  rule_condition: string
  reason: string
  /** subject=action：申请执行的那一次调用，批准后系统原样执行。 */
  call?: { tool: string; arguments: unknown }
  status: ApprovalStatus
  note: string
  decided_by?: string
  decided_at?: string
  created_at: string
}

/** 收件箱里的一次审批（连同所属任务与它审的东西）。 */
export interface ApprovalItem extends ApprovalRecord {
  /** subject=action：执行者取走决定、从断点继续的时刻（批准的调用此刻执行）。 */
  resumed_at?: string
  task_goal: string
  task_active: boolean
  /** 任务的下发来源（direct / proxy）：对话入口按它分栏。 */
  task_source: string
  conversation_id?: string
  /** subject=action：动作指令（背景）。 */
  instruction?: string
  /** subject=claim：假设陈述（背景）。 */
  statement?: string
  /** subject=claim：复现配方（复现验证会按它执行其中的操作，可能不止一次）。 */
  recipe?: unknown
}

/** 决定人的展示名：审批记录里记的是 `user:<用户名>`，给人看时只留用户名。 */
export function actorLabel(who?: string): string {
  return (who ?? '').replace(/^user:/, '')
}

// ── 通用约束 ─────────────────────────────────────────────────────────

export async function listConstraints(): Promise<StandingConstraint[]> {
  return (await get<{ constraints: StandingConstraint[] }>('/constraints')).constraints
}

export async function createConstraint(body: string, enabled = true): Promise<StandingConstraint> {
  return (await post<{ constraint: StandingConstraint }>('/constraints', { body, enabled })).constraint
}

export async function updateConstraint(id: string, body: string, enabled: boolean): Promise<StandingConstraint> {
  return (await put<{ constraint: StandingConstraint }>(`/constraints/${encodeURIComponent(id)}`, { body, enabled })).constraint
}

export async function deleteConstraint(id: string): Promise<void> {
  await del<{ ok: boolean }>(`/constraints/${encodeURIComponent(id)}`)
}

// ── 审批规则 ─────────────────────────────────────────────────────────

export async function listApprovalRules(): Promise<ApprovalRule[]> {
  return (await get<{ rules: ApprovalRule[] }>('/approval-rules')).rules
}

export async function createApprovalRule(draft: ApprovalRuleDraft): Promise<ApprovalRule> {
  return (await post<{ rule: ApprovalRule }>('/approval-rules', draft)).rule
}

export async function updateApprovalRule(id: string, draft: ApprovalRuleDraft): Promise<ApprovalRule> {
  return (await put<{ rule: ApprovalRule }>(`/approval-rules/${encodeURIComponent(id)}`, draft)).rule
}

export async function deleteApprovalRule(id: string): Promise<void> {
  await del<{ ok: boolean }>(`/approval-rules/${encodeURIComponent(id)}`)
}

// ── 审批 ─────────────────────────────────────────────────────────────

export interface ApprovalQuery {
  status: 'pending' | 'all'
  task?: string
  limit?: number
  offset?: number
}

export function listApprovals(q: ApprovalQuery): Promise<{ approvals: ApprovalItem[]; total: number }> {
  const p = new URLSearchParams({ status: q.status })
  if (q.task) p.set('task', q.task)
  if (q.limit) p.set('limit', String(q.limit))
  if (q.offset) p.set('offset', String(q.offset))
  return get<{ approvals: ApprovalItem[]; total: number }>(`/approvals?${p.toString()}`)
}

export async function countPendingApprovals(): Promise<number> {
  return (await get<{ pending: number }>('/approvals/count')).pending
}

export async function getApproval(id: string): Promise<ApprovalItem> {
  return (await get<{ approval: ApprovalItem }>(`/approvals/${encodeURIComponent(id)}`)).approval
}

/** 人的决定：approve 批准（批注可空）；reject 驳回这一次调用（理由必填，交还执行者并让规划者避开等效操作）。 */
export async function decideApproval(id: string, decision: 'approve' | 'reject', note: string): Promise<void> {
  await post<{ approval: unknown }>(`/approvals/${encodeURIComponent(id)}/decision`, { decision, note })
}

// ── 批次约束 ─────────────────────────────────────────────────────────

/** 改写批次约束：同一批的全部任务从下一次推理起按新约束做。 */
export async function updateBatchConstraints(assignmentId: string, constraints: string): Promise<void> {
  await put<{ ok: boolean }>(`/assignments/${encodeURIComponent(assignmentId)}/constraints`, { constraints })
}
