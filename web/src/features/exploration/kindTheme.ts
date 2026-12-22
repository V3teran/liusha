/**
 * 探索图节点 kind 视觉档案与内容提取。
 *
 * accent 是"图形角色"用色（色条/图标/Handle/小地图色块/LOD 底色），
 * 硬约束：亮暗两主题背景上均 ≥3.3:1。400 系粉彩在浅色背景仅 1.8–2.6:1
 * 会没入白底，故统一取 500/600 系中间调；色相延续 agentColor.ts 的
 * 四 Agent 谱系（紫/绿/蓝/粉 = 规划/执行/评估/监察的产出联想）。
 * 文字一律用文本 token（小号彩字在任何主题都难保 4.5:1，不拿色相冒险）。
 */

import type { LucideIcon } from 'lucide-react'
import { Crosshair, Zap, Eye, ShieldCheck, CircleHelp } from 'lucide-react'
import { actorLabel, type ApprovalRecord } from '@/api/governance'
import type { GraphNode, LeadClosure, LeadSpec, NodeKind, VerificationStatus } from '@/api/explorationgraph'
import { operationLine, REQUESTER_LABEL } from '@/features/governance/approvalText'
import { shortDateTime } from '@/lib/format'
import { PRIORITY_META } from './priority'
import { severityTextColor } from '@/lib/severity'

export interface KindProfile {
  icon: LucideIcon
  label: string
  accent: string
}

export const KIND_PROFILES: Record<NodeKind, KindProfile> = {
  objective: { icon: Crosshair, label: '目标', accent: '#8b5cf6' },
  action: { icon: Zap, label: '动作', accent: '#059669' },
  observation: { icon: Eye, label: '观测', accent: '#0284c7' },
  result: { icon: ShieldCheck, label: '结果', accent: '#ec4899' },
}

const FALLBACK_PROFILE: KindProfile = { icon: CircleHelp, label: '未知', accent: '#64748b' }

export function kindProfile(kind: string): KindProfile {
  return KIND_PROFILES[kind as NodeKind] ?? FALLBACK_PROFILE
}

export const KIND_ORDER: NodeKind[] = ['objective', 'action', 'observation', 'result']

/* ========== 状态机（objective/action） ========== */

export interface StateMeta {
  label: string
  /** 状态点颜色（走语义 token，随主题） */
  dotClass: string
}

export const STATE_META: Record<string, StateMeta> = {
  open: { label: '待处理', dotClass: 'bg-status-neutral' },
  running: { label: '执行中', dotClass: 'bg-status-info motion-safe:animate-pulse' },
  // 要做的调用比中审批规则，停下来等人决定（不由任何运行持有）
  awaiting_approval: { label: '待批准', dotClass: 'bg-status-warning' },
  completed: { label: '已完成', dotClass: 'bg-status-success' },
  // action：执行预算耗尽；派生目标：规划者以「走到头」关闭——两者都是「已穷尽」
  exhausted: { label: '已穷尽', dotClass: 'bg-status-warning' },
  failed: { label: '失败', dotClass: 'bg-status-error' },
  // 没做完就被收回（任务结束、目标调整），不含对错判断；方向是规划者以「放弃 / 已无必要」关闭
  aborted: { label: '已中止', dotClass: 'bg-status-neutral' },
  // 监察者或用户判定这一步不该做
  rejected: { label: '已否决', dotClass: 'bg-status-error' },
}

export function stateMeta(state?: string): StateMeta | null {
  if (!state) return null
  return STATE_META[state] ?? { label: state, dotClass: 'bg-status-neutral' }
}

export interface StateOption {
  value: string
  label: string
  count: number
}

/**
 * 状态筛选的选项：只列这张图里实际有的状态，按生命周期的先后，带上节点数——图上没有的状态
 * 不占位。当前选中的状态即使图上已经没有也留着，否则下拉框显示的与生效的筛选对不上。
 */
export function stateOptions(byState: Record<string, number>, current: string): StateOption[] {
  return Object.keys(STATE_META)
    .filter((value) => (byState[value] ?? 0) > 0 || value === current)
    .map((value) => ({ value, label: STATE_META[value].label, count: byState[value] ?? 0 }))
}

/* ========== 优先级 / 验证状态 / 复杂度 / 观察分类 ========== */

/** 假设观察的验证状态（事实观察与结果没有验证状态） */
export const VERIFICATION_META: Record<VerificationStatus, string> = {
  pending: '待验证',
  verifying: '验证中',
  awaiting_approval: '待批准',
  confirmed: '已坐实',
  refuted: '已证伪',
  inconclusive: '无定论',
}

export function verificationMeta(status?: VerificationStatus): string | null {
  if (!status) return null
  return VERIFICATION_META[status] ?? status
}

/**
 * 无定论的原因（假设节点 metadata 的 inconclusive_reason，与后端 evaluator /
 * explorationgraph 的原因字面量同一词表）。两种原因互斥，各有各的处置，所以卡片的状态位
 * 直接写原因：「无定论」只说明没有结论，为什么没有结论才是看图的人要知道的。人驳回了验证
 * 要做的一步（not_approved），或评估环节没跑通（judge_unavailable）。没记原因的（原因字段
 * 落库之前的假设）与词表之外的仍写「无定论」。
 */
export const INCONCLUSIVE_REASON_LABEL: Record<string, string> = {
  not_approved: '人驳回',
  judge_unavailable: '评估没跑通',
}

function inconclusiveReason(node: GraphNode): string {
  if (node.verification_status !== 'inconclusive') return ''
  const reason = metadataOf(node).inconclusive_reason
  return typeof reason === 'string' ? reason : ''
}

/** 无定论的说明（metadata 的 inconclusive_detail：人驳回时的理由……）；没有为空。 */
export function inconclusiveDetail(node: GraphNode): string {
  const detail = metadataOf(node).inconclusive_detail
  return typeof detail === 'string' ? detail.trim() : ''
}

/** 假设的验证状态在卡片与详情里的叫法：无定论写原因（见 INCONCLUSIVE_REASON_LABEL）。 */
export function verificationLabel(node: GraphNode): string | null {
  const reason = inconclusiveReason(node)
  if (reason) return INCONCLUSIVE_REASON_LABEL[reason] ?? verificationMeta('inconclusive')
  return verificationMeta(node.verification_status)
}


export const COMPLEXITY_META: Record<string, string> = {
  simple: '简单',
  moderate: '中等',
  complex: '复杂',
}

export const OBSERVATION_CATEGORY_META: Record<string, string> = {
  entity: '实体',
  access: '访问',
  structure: '结构',
  behavior: '行为',
  note: '笔记',
  hypothesis: '假设',
}

/* ========== 线索（事实观察上的信号） ========== */

/**
 * 线索标记的颜色（卡片四边的描边与右上角的脚印）。亮暗两主题通用的固定色，取值以「两主题的
 * 画布底与卡片淡底上均 ≥3:1 图形对比度」为硬约束（浅色底 3.4、深色底 5.4）。图上的类别色与
 * 关系线都是冷色（蓝、绿、紫、青、灰），暖色里红归优先级、玫红归结果，橙色留给线索——整张图
 * 上只有线索用它。它刻意不取「跟进」线的颜色：线表达两个节点的关系，标记表达「这条路还没
 * 走到头」，两件事不共用一个颜色。
 */
export const LEAD_ACCENT = '#ea580c'
/** 跟进连线的青色：被认领推进中的线索脚印与描边取它，与跟进线同色 */
export const PURSUES_ACCENT = '#0d9488'

/** 方向关闭类别的展示文案（与后端 explorationgraph.DirectionClosureKind 同一词表） */
export const DIRECTION_CLOSURE_META: Record<string, string> = {
  reached: '达成',
  exhausted: '已走到头',
  abandoned: '放弃',
  moot: '已无必要',
}

/**
 * 方向的关闭说明：类别加理由，监察者复核时有过异议的另起一行写出异议。开着的方向返回空串。
 */
export function directionClosureText(node: GraphNode): string {
  const closure = node.direction_closed
  if (!closure) return ''
  const label = DIRECTION_CLOSURE_META[closure.kind] ?? closure.kind
  const reason = closure.reason.trim()
  const head = reason ? `${label}：${reason}` : label
  return closure.objection ? `${head}\n监察者的异议：${closure.objection}` : head
}

/** 线索关闭类别的展示文案（与后端 explorationgraph.LeadClosureKind 同一词表） */
export const LEAD_CLOSURE_META: Record<string, string> = {
  not_worth: '价值够不上一个动作',
  out_of_scope: '超出任务目标',
  premise_refuted: '前提已证伪',
  exhausted: '已走到头',
  blocked: '受阻',
  moot: '已无必要',
  concluded: '已有结论',
  dry: '干涸',
  vetoed: '被否决关闭',
}

export interface LeadMeta {
  /** 已关闭（规划层判定不再跟进，或由跟进的结局结算） */
  closed: boolean
  /** 关闭原因全文：类别加理由（仅已关闭、且记下了原因时有） */
  detail: string
  /** 线索的三样：下一步、要弄清、能换来什么。线索成为结构化字段之前落图的没有（都是空串） */
  spec: LeadSpec
}

/** 线索的三样里有没有写得出的（旧线索三样皆空） */
export function leadHasSpec(spec: LeadSpec): boolean {
  return spec.next !== '' || spec.question !== '' || spec.potential !== ''
}

/** 线索的悬停说明：三样各一行；旧线索只有一句通用的说明 */
export function leadHint(meta: LeadMeta): string {
  const generic = '执行者已踩通、尚未推进到结论的路径'
  if (!leadHasSpec(meta.spec)) return `线索：${generic}`
  return ['线索：' + generic, `下一步：${meta.spec.next}`, `要弄清：${meta.spec.question}`, `能换来：${meta.spec.potential}`].join('\n')
}

function metadataOf(node: GraphNode): Record<string, unknown> {
  return node.metadata && typeof node.metadata === 'object' ? (node.metadata as Record<string, unknown>) : {}
}

/**
 * 线索是事实观察带的延伸说明（节点的顶层字段 lead）：这条路走得通、还没走到结论，连同
 * 下一步做什么、要弄清什么、能换来什么。假设观察不成线索。开着还是关了、为什么关，按后端推导的
 * lead_closure（规划层的决定、跟进的结局、依据的事实被更正），页面不自己再推一遍。
 */
export function leadMeta(node: GraphNode): LeadMeta | null {
  if (node.kind !== 'observation' || node.verification_status || !node.lead) return null
  const spec = node.lead
  const closure: LeadClosure | undefined = node.lead_closure
  if (!closure) return { closed: false, detail: '', spec }
  const kindLabel = LEAD_CLOSURE_META[closure.kind] ?? closure.kind
  const reasonText = closure.reason.trim()
  const head = kindLabel && reasonText ? `${kindLabel}：${reasonText}` : kindLabel || reasonText
  const detail = closure.objection ? `${head}\n监察者的异议：${closure.objection}` : head
  return { closed: true, detail, spec }
}

/**
 * 事实的更正说明：规划层判定这条事实不再成立时记下的理由（fact_corrected）。旧陈述留在图上
 * 不删不改，但不再作依据。仍作依据的事实返回空串。
 */
export function correctionText(node: GraphNode): string {
  return node.fact_corrected ? node.fact_corrected.reason.trim() : ''
}

/** 动作否决的范围（metadata.rejected_scope）：只否决这一步，还是连它跟进的线索一起。用户否决一律只否决这一步。 */
export function rejectionScope(node: GraphNode): 'step' | 'lead' | null {
  if (node.state !== 'rejected') return null
  return metadataOf(node).rejected_scope === 'lead' ? 'lead' : 'step'
}

/* ========== 审批（动作与假设上的标记） ========== */

/** 审批标记的状态：等人批准，或人已决定（批准 / 驳回）。 */
export type ApprovalMarkState = 'pending' | 'approved' | 'rejected'

/**
 * 审批三态的颜色：角上的标记（圆牌的环与手掌）与卡片的描边都取它，同态同色——黄 = 等人批准，
 * 绿 = 人已批准，红 = 人已驳回。图上只认这一种标记（一只手掌），是哪一态看颜色；走语义 token，
 * 随主题。
 */
export const APPROVAL_ACCENT: Record<ApprovalMarkState, string> = {
  pending: 'var(--status-warning)',
  approved: 'var(--status-success)',
  rejected: 'var(--status-error)',
}

/**
 * 节点此刻是否在等人批准：动作看状态（执行者被拦下），假设看验证状态（评估者被拦下）。图上凡是
 * 「待批准」的节点都由它判定——卡片的标记、状态筛选的计数与过滤同一个口径。
 */
export function awaitingApproval(node: GraphNode): boolean {
  return node.state === 'awaiting_approval' || node.verification_status === 'awaiting_approval'
}

/**
 * 节点身上审批标记的状态（卡片上的标记见 ApprovalMark）。等不等批准看节点自己
 * （awaitingApproval）；人决定过没有、决定是什么看节点最近一次的审批（图接口带出）。
 * 已收回的不留标记：节点经别的路径离开了待批准（目标调整、方向关闭、任务结束），人没有
 * 看过它，谈不上审过。颜色见 APPROVAL_ACCENT。
 */
export function approvalMark(node: GraphNode): ApprovalMarkState | null {
  if (awaitingApproval(node)) return 'pending'
  const status = node.approval?.status
  return status === 'approved' || status === 'rejected' ? status : null
}

/** 人驳回之后这次调用的去向：执行者跳过它、做完动作的其余部分（连动作一起否决的，其余步骤也不做，智能体
 *  只交回已经查明的事实）；评估者少了验证要的一步，假设记为无定论。 */
function rejectedConsequence(a?: ApprovalRecord): string {
  if (a?.requested_by === 'evaluator') return '这次调用不执行，这条假设记为无定论'
  return a?.veto_action ? '动作被否决，其余步骤不做，智能体只交回已经查明的事实' : '这次调用不执行，动作的其余部分照做'
}

/**
 * 审批标记的悬停说明：等人批准的写拦下了谁、规则、原因与要做的操作；人已决定的写决定的结果、
 * 谁在何时决定、规则与批注或理由。
 */
export function approvalHint(node: GraphNode): string {
  const mark = approvalMark(node)
  if (!mark) return ''
  const a = node.approval
  const rule = a ? `规则：${a.rule_code}「${a.rule_name}」` : ''
  if (mark === 'pending') {
    const who = a ? (REQUESTER_LABEL[a.requested_by] ?? a.requested_by) : '智能体'
    return [
      `审批：${who}要做的这次调用比中规则，停下来等人决定`,
      rule,
      a?.reason ? `原因：${a.reason}` : '',
      ...(a?.operations ?? []).map((op) => `操作：${operationLine(op)}`),
    ]
      .filter(Boolean)
      .join('\n')
  }
  const who = [actorLabel(a?.decided_by), shortDateTime(a?.decided_at ?? '')].filter(Boolean).join('，')
  return [
    `审批：${mark === 'approved' ? '人已批准——系统先执行这次调用，再接着做' : `人已驳回——${rejectedConsequence(a)}`}${who ? `（${who}）` : ''}`,
    rule,
    a?.note ? `${mark === 'approved' ? '批注' : '理由'}：${a.note}` : '',
  ]
    .filter(Boolean)
    .join('\n')
}

/* ========== 内容提取（content 按 kind 多态） ========== */

function contentOf(node: GraphNode): Record<string, unknown> {
  return node.content && typeof node.content === 'object' ? (node.content as Record<string, unknown>) : {}
}

/** 各 kind 的主文本字段（领域载荷的首字段） */
const TITLE_FIELD: Record<string, string> = {
  objective: 'description',
  action: 'instruction',
  observation: 'statement',
  result: 'statement',
}

/** 卡片与详情面板共用的节点主文本 */
export function nodeTitle(node: GraphNode): string {
  const field = TITLE_FIELD[node.kind]
  const v = field ? contentOf(node)[field] : undefined
  return v != null && v !== '' ? String(v) : ''
}

/** 结果节点的主张类型展示名：优先取后端按词表解析的 class_name，缺席时兜底读 metadata.claim_class。 */
export function resultClassLabel(node: GraphNode): string | undefined {
  if (node.kind !== 'result') return undefined
  if (typeof node.class_name === 'string' && node.class_name.trim()) {
    return node.class_name.trim()
  }
  const raw = metadataOf(node).claim_class
  return typeof raw === 'string' && raw.trim() ? raw.trim() : undefined
}

export interface NodeChips {
  /** 状态（objective/action） */
  state?: StateMeta
  /** 观察分类 */
  category?: string
  /** 结果类型（仅 result，后端按发现词表给出的展示名，如 Flag / SQL 注入） */
  claimClass?: string
  /** 验证状态文字标签（仅假设观察） */
  verification?: string
  /** 高优先级（假设与结果的优先级即严重度；仅 P0/P1 上卡，避免噪音） */
  priority?: { code: string; color: string } // color：等级色当裸文字的取色（severityTextColor）
  /** 加急（规划者标的，一轮至多一个）：空位不够时先派 */
  urgent?: true
  /** 线索（事实观察带的 lead）：卡片上的标记见 ExplorationNodeCard */
  lead?: { closed: boolean; detail: string; spec: LeadSpec }
  /** 已被更正（事实观察）：旧陈述不再成立，卡片上的主文本划掉 */
  corrected?: true
}

/** 卡片底部徽章行的取值（详情面板另有更全的展示） */
export function nodeChips(node: GraphNode): NodeChips {
  const c = contentOf(node)
  const chips: NodeChips = {}

  if (node.state) chips.state = stateMeta(node.state) ?? undefined

  if (node.kind === 'observation') {
    const cat = typeof c.category === 'string' ? c.category : ''
    chips.category = OBSERVATION_CATEGORY_META[cat] ?? (cat || undefined)
    chips.verification = verificationLabel(node) ?? undefined
  }

  if (node.kind === 'result') {
    chips.claimClass = resultClassLabel(node)
  }

  const lead = leadMeta(node)
  if (lead) chips.lead = { closed: lead.closed, detail: lead.detail, spec: lead.spec }
  if (node.fact_corrected) chips.corrected = true

  if (node.kind === 'action' && node.urgent) chips.urgent = true

  if (node.priority === 'critical' || node.priority === 'high') {
    chips.priority = {
      code: PRIORITY_META[node.priority].code,
      color: severityTextColor(node.priority),
    }
  }

  return chips
}
