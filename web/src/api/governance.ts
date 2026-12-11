import { del, get, post, put } from './client'

// 约束与人工审批。
//
// 约束：探索的范围（不碰什么）。通用约束对全部任务生效（「约束」页），批次约束是新建任务时为
// 这一批写的一段文字。四个智能体都看得到、自己守，监察者否决违反约束的动作。
// 审批规则：哪些操作做之前要先经人批准（「审批规则」页），写的是「哪个工具、参数满足什么条件」。
// 执行者、评估者每次对外做事之前，系统拿规则逐条比，比中了就停下来问人——不调用模型，只认
// 规则里写明的；没有规则就没有审批。
// 审批：被拦下的一次调用等人决定，由人在「审批」收件箱、对话时间线或探索图上决定。人对一个
// 操作的决定在本任务里一直作数：同样的操作不再问第二遍（批准过的照做，驳回过的不做）。

/** 一条通用约束。code 是永久编号（C1…），建立时分配、不复用。 */
export interface StandingConstraint {
  id: string
  code: string
  body: string
  enabled: boolean
  created_at: string
  updated_at: string
}

/** 参数值与给的值怎样算相符：是（相等）/ 包含（不分大小写）/ 正则（RE2，区分大小写，要忽略写 (?i)）。 */
export type RuleMatch = 'is' | 'contains' | 'regex'

/** 对一个参数的条件：field 缺省或空 = 任意参数（其中一个满足即可）；values 里任一个相符即满足。 */
export interface RuleCondition {
  field?: string
  match: RuleMatch
  values: string[]
}

/** 一条触发条件：tool 缺省或空 = 任意工具；conditions 全部满足（缺省 = 这个工具的每一次操作）。 */
export interface RuleTrigger {
  tool?: string
  conditions?: RuleCondition[]
}

/** 一条审批规则。triggers 满足任意一条即要先经人批准；scenarios 为 null = 全部任务适用；code 是永久编号（H1…）。 */
export interface ApprovalRule {
  id: string
  code: string
  name: string
  /** 为什么这类操作要先问人：写在规则页上，也交给执行者与评估者。 */
  description: string
  triggers: RuleTrigger[]
  scenarios: string[] | null
  enabled: boolean
  /** 出厂规则：没改过的随新版更新，删除后留在列表里（deleted）、可恢复。 */
  builtin: boolean
  /** 出厂规则被改过（改过的不再随新版更新）。 */
  modified: boolean
  /** 被删除的出厂规则：不生效，可恢复。 */
  deleted: boolean
  created_at: string
  updated_at: string
}

export interface ApprovalRuleDraft {
  name: string
  description: string
  triggers: RuleTrigger[]
  scenarios: string[] | null
  enabled: boolean
}

/** 规则能写的一个参数：values 是它的全部取值（有固定取值时，「是」只能从中选）。 */
export interface OperationField {
  name: string
  description: string
  values?: string[]
}

/** 规则能写的一个工具（会作用到外部的工具）与它的参数。 */
export interface OperationSpec {
  tool: string
  fields: OperationField[]
}

/** 一次调用要对外做的一件事：哪个工具，连同整理过的参数（规则按它比，「同样的操作」也按它认）。 */
export interface Operation {
  tool: string
  fields: Record<string, string>
}

/** 被拦下的一方：执行者或评估者（两者拦法一样——停在要做的那次调用之前）。 */
export type ApprovalRequester = 'executor' | 'evaluator'

/** 待批准 / 已批准 / 已驳回 / 已收回（节点已不在等批准：目标调整、方向关闭、任务结束……）。 */
export type ApprovalStatus = 'pending' | 'approved' | 'rejected' | 'withdrawn'

/** 一次审批及其决定。收件箱里连同所属任务见 ApprovalItem；探索图按节点带出它最近一次的审批。 */
export interface ApprovalRecord {
  id: string
  task_id: string
  node_id: string
  requested_by: ApprovalRequester
  rule_code: string
  rule_name: string
  /** 比中了哪条规则的哪条触发条件（系统生成）。 */
  reason: string
  /** 被拦下的那一次调用：批准后系统先执行它，智能体再从停下的地方接着做。 */
  call?: { tool: string; arguments: unknown }
  /** 这次调用里比中规则的操作：人决定的就是它们。 */
  operations?: Operation[]
  status: ApprovalStatus
  note: string
  /** 人驳回执行者的申请时连动作一起否决了：动作的其余部分不再做，智能体只交回已经查明的事实。 */
  veto_action?: boolean
  decided_by?: string
  decided_at?: string
  created_at: string
}

/** 收件箱里的一次审批（连同所属任务与背景）。 */
export interface ApprovalItem extends ApprovalRecord {
  /** 智能体取走决定、从停下的地方接着做的时刻（批准的调用此刻执行）。 */
  resumed_at?: string
  task_goal: string
  task_active: boolean
  /** 任务的下发来源（direct / proxy）：对话入口按它分栏。 */
  task_source: string
  conversation_id?: string
  /** 执行者被拦下时：它在做的动作（背景）。 */
  instruction?: string
  /** 评估者被拦下时：它在验证的发现（背景）。 */
  statement?: string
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

/** 删除一条规则：自建的直接删掉；出厂的留在列表里标为已删除，可恢复。 */
export async function deleteApprovalRule(id: string): Promise<void> {
  await del<{ ok: boolean }>(`/approval-rules/${encodeURIComponent(id)}`)
}

/** 恢复一条被删除的出厂规则。 */
export async function restoreApprovalRule(id: string): Promise<void> {
  await post<{ ok: boolean }>(`/approval-rules/${encodeURIComponent(id)}/restore`, {})
}

/** 批量操作的种类。 */
export type RuleBatchAction = 'enable' | 'disable' | 'delete'

/**
 * 一次启用、停用或删除多条规则：后端一条语句做完，要么都成、要么都不成（启用超出合计上限时一条
 * 都不改）。返回实际改动的条数（已经是这个状态的、已删除的不计）。
 */
export async function batchApprovalRules(ids: string[], action: RuleBatchAction): Promise<number> {
  return (await post<{ affected: number }>('/approval-rules/batch', { ids, action })).affected
}

/** 规则能写的工具与参数（执行者与评估者能调用的工具）。 */
export async function getApprovalCatalog(): Promise<OperationSpec[]> {
  return (await get<{ tools: OperationSpec[] }>('/approval-rules/catalog')).tools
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

/** 人的决定：approve 批准（批注可空）；reject 驳回这一次调用（理由必填，交给智能体）；vetoAction 连动作
 *  一起否决（只对执行者的申请成立）：这次调用与其余步骤都不做，智能体只交回已经查明的事实。 */
export async function decideApproval(id: string, decision: 'approve' | 'reject', note: string, vetoAction = false): Promise<void> {
  await post<{ approval: unknown }>(`/approvals/${encodeURIComponent(id)}/decision`, { decision, note, veto_action: vetoAction })
}

// ── 批次约束 ─────────────────────────────────────────────────────────

/** 改写批次约束：同一批的全部任务从下一次推理起按新约束做。 */
export async function updateBatchConstraints(assignmentId: string, constraints: string): Promise<void> {
  await put<{ ok: boolean }>(`/assignments/${encodeURIComponent(assignmentId)}/constraints`, { constraints })
}
