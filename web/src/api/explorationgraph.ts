/**
 * 探索图 API 客户端（会话维度：经 conversation 关联的 task 解析）
 */

import { get } from './client'
import type { ApprovalRecord } from './governance'

export type NodeKind = 'objective' | 'action' | 'observation' | 'result'

/** 假设观察的验证状态：待验证 → 验证中（评估者已领走）→ 已坐实（晋升结果）/ 已证伪（检验过、没成立）/ 无定论（没被检验：人驳回了验证要做的一步、评估环节没跑通；原因在 metadata 的 inconclusive_reason）；复现要先经人批准的另停在待批准 */
export type VerificationStatus = 'pending' | 'verifying' | 'awaiting_approval' | 'confirmed' | 'refuted' | 'inconclusive'

/** 事实观察带的线索：这条路走得通、还没走到结论。三样缺一不成线索（写入时把关） */
export interface LeadSpec {
  /** 下一步：沿这条事实具体做什么 */
  next: string
  /** 要弄清的结论 */
  question: string
  /** 推进价值：走通了能换来什么 */
  potential: string
}

/** 线索被规划层关闭时记下的类别与理由；objection 是监察者的异议（看过规划者的回应仍不同意） */
export interface LeadClosure {
  kind: string
  reason: string
  objection?: string
}

/** 方向被规划层关闭时记下的类别、理由与（达成时）支撑它的结果；objection 同 LeadClosure */
export interface DirectionClosure {
  kind: string
  reason: string
  results?: string[]
  objection?: string
}

/** 事实观察被规划层更正时记下的批注：旧陈述不再成立，取而代之的是更正者（更晚的事实观察或已坐实的结果） */
export interface FactCorrection {
  /** 更正者的节点编号（本图内的事实观察或结果） */
  by_observation: string
  reason: string
  at: string
}

export interface GraphNode {
  id: string
  task_id: string
  kind: NodeKind
  /** 按 kind 多态的业务载荷（后端 json.RawMessage） */
  content: unknown
  /** objective/action 专属：状态机 */
  state?: string
  /** 假设观察专属：验证状态（事实观察与结果没有） */
  verification_status?: VerificationStatus
  /** 事实观察专属：线索（假设、动作、目标、结果没有）。线索成为结构化字段之前落图的没有三样（都是空串） */
  lead?: LeadSpec
  /**
   * 线索此刻的关闭（后端推导，与规划者看到的同一份）：规划层的关闭决定、跟进动作的结局（有结论、
   * 干涸、被否决）、依据的事实被更正，先到的为准。没有 = 线索开着
   */
  lead_closure?: LeadClosure
  /** 方向（派生目标）专属：规划层关闭它时记下的类别与理由；没有 = 开着 */
  direction_closed?: DirectionClosure
  /** 事实观察专属：规划层更正它时记下的更正者与理由；没有 = 仍作依据。被更正的事实不再当真，它上面的线索随之关闭 */
  fact_corrected?: FactCorrection
  /** action 专属：复杂度 */
  complexity?: string
  /** 主张的优先级（假设与结果）：渗透测试里即严重度。动作与目标没有 */
  priority?: string
  /** 结果节点的主张类型展示名（由后端按发现类型词表解析；自定义类别原样返回） */
  class_name?: string
  /** 规划者给动作标的加急（一轮至多一个）：执行者的空位不够时先派，仅次于用户指派的 */
  urgent?: boolean
  source_type: string
  /** action 专属：阻塞原因 */
  state_reason?: string
  /** 领域扩展字段（refute_reason、rejected_by 等） */
  metadata?: unknown
  /** 有过审批的节点带上它最近一次的审批：等不等批准看上面的状态与验证状态，人决定过没有、决定是什么看这里 */
  approval?: ApprovalRecord
  created_at: string
  updated_at: string
}

export interface GraphEdge {
  src_id: string
  dst_id: string
  /** generates 推导链（目标 → 动作 → 观察 → 结果）/ triggers 结果催生方向或动作 / pursues 动作跟进线索（动作 → 线索）；后端约束小写 */
  rel: string
  created_at: string
}

/** 任务的完整探索图（节点 + 边）：探索图属于任务。 */
export async function getTaskGraph(taskId: string): Promise<ExplorationGraph> {
  return get<ExplorationGraph>(`/tasks/${encodeURIComponent(taskId)}/exploration/graph`)
}

export interface ExplorationGraph {
  nodes: GraphNode[]
  edges: GraphEdge[]
}

export interface Verification {
  id: string
  task_id: string
  node_id: string
  repro: unknown
  outcome: 'confirmed' | 'refuted' | 'inconclusive'
  evidence: unknown
  duration_ms: number
  created_at: string
}

/** 结算里的一件事：节点与它的陈述；有争议的关闭另带关闭的类别、理由与监察者的异议 */
export interface SettlementItem {
  id: string
  statement: string
  kind?: string
  reason?: string
  objection?: string
}

/** 任务的结算：各类事项的结局计数与还没交代的事（任务进行中读到的是此刻的账） */
export interface Settlement {
  results: number
  /** 已关闭的线索 / 方向按关闭类别计数（还开着的在 outstanding）；已出圈的假设按验证结论计数 */
  closed_leads: Record<string, number> | null
  closed_directions: Record<string, number> | null
  settled_hypotheses: Record<string, number> | null
  /** 有争议的关闭：监察者看过规划者的回应仍不同意的线索与方向 */
  disputed: SettlementItem[]
  outstanding: {
    leads: SettlementItem[]
    directions: SettlementItem[]
    hypotheses: SettlementItem[]
    actions: SettlementItem[]
  }
}

export async function getTaskSettlement(taskId: string): Promise<Settlement> {
  return get<Settlement>(`/tasks/${encodeURIComponent(taskId)}/exploration/settlement`)
}

/** 任务的验证审计链（每次复现判定的机器证据，时间倒序；node_id 回挂图节点）。 */
export async function getTaskVerifications(taskId: string): Promise<{ verifications: Verification[] }> {
  return get(`/tasks/${encodeURIComponent(taskId)}/exploration/verifications`)
}
