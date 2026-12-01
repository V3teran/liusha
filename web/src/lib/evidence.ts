/**
 * 复现与验证证据的共享视图模型：同时服务「发现抽屉」与「探索图节点详情」。
 *
 * 两处数据源形态略有不同：
 *  - 发现台账（FindingRow）：外层 evaluation 含 verification_tier / judge_reasoning，重放明细在 evaluation.evidence；
 *  - 探索图验证记录（Verification）：verification.evidence 本身是扁平对象（verification_tier / reasoning / 重放明细同层）。
 * 本模块把两者归一成同一份结构化视图：复现步骤或命令、坐实判据、机器证据与评估理由。
 * 纯函数，无外部副作用。
 */

import type { Verification } from '@/api/explorationgraph'

export interface EvidenceView {
  /** 配方呈现形态：command = http 配方转 curl 命令；steps = steps 配方自然语言步骤。 */
  reproKind: 'command' | 'steps' | null
  /** 复现内容：http 配方为可复制的 curl 等价命令；steps 配方为完整步骤正文。 */
  reproText: string | null
  /** steps 配方的坐实判据（assert.description）。 */
  assertDescription: string | null
  /** 机器断言（主张成立的判据明细，逐条展示）。 */
  assertReasons: string[]
  /** 验证请求：URL / 方法 / 状态码 / 响应片段。 */
  request: { method: string; url: string; status: number | null; bodySnippet: string | null } | null
  /** baseline 对照（有则展示差分逻辑：正常态 vs 验证态）。 */
  baseline: { url: string; status: number | null } | null
  /** 评估理由（为什么判定成立或证伪）。 */
  judgeReasoning: string | null
  /** 验证档位：full_gate = 机器复放 + 终判 / judge_only = 仅终判。 */
  tier: string | null
}

/** 验证档位的中文展示名。 */
export function tierLabel(tier: string): string {
  if (tier === 'full_gate') return '机器复放 + 终判'
  if (tier === 'judge_only') return '仅终判'
  return tier
}

/** 视图里是否至少有一项可展示的结构化内容。 */
export function hasEvidenceContent(ev: EvidenceView): boolean {
  return Boolean(
    ev.reproText ||
      ev.assertDescription ||
      ev.assertReasons.length > 0 ||
      ev.request ||
      ev.judgeReasoning,
  )
}

/** POSIX shell 单引号转义：整体包进单引号，内部 ' 写作 '\''——任何字节都按字面传给 curl。 */
function shellQuote(value: string): string {
  return `'${value.replace(/'/g, `'\\''`)}'`
}

/** HTTP 方法白名单形态（RFC 7230 token 子集）；不合法时落 GET，不让该字段进入命令。 */
function safeMethod(method: unknown): string {
  const m = String(method ?? 'GET').toUpperCase()
  return /^[A-Z]+$/.test(m) ? m : 'GET'
}

function asRecord(v: unknown): Record<string, any> {
  return v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, any>) : {}
}

function parseEvidenceView(
  tier: string | null,
  judgeReasoning: string | null,
  evidence: Record<string, any>,
  rp: Record<string, any>,
): EvidenceView {
  let reproKind: EvidenceView['reproKind'] = null
  let reproText: string | null = null
  const recipe = asRecord(rp.recipe)
  if (recipe.request && typeof recipe.request === 'object') {
    const req = asRecord(recipe.request)
    const parts = [`curl -X ${safeMethod(req.method)} ${shellQuote(String(req.url ?? ''))}`]
    const headers = asRecord(req.headers)
    if (Object.keys(headers).length > 0) {
      for (const [k, v] of Object.entries(headers)) {
        parts.push(`  -H ${shellQuote(`${k}: ${String(v)}`)}`)
      }
    }
    if (req.body) parts.push(`  -d ${shellQuote(String(req.body))}`)
    reproKind = 'command'
    reproText = parts.join(' \\\n')
  } else if (typeof recipe.steps === 'string' && recipe.steps.trim()) {
    reproKind = 'steps'
    reproText = recipe.steps.trim()
  }

  const assertObj = asRecord(rp.assert)
  const assertDescription =
    typeof assertObj.description === 'string' && assertObj.description.trim()
      ? assertObj.description.trim()
      : null

  const assertReasons: string[] = Array.isArray(evidence.assert_reasons)
    ? evidence.assert_reasons.map(String)
    : []

  const reqUrl = evidence.url || recipe.request?.url
  const request: EvidenceView['request'] = reqUrl
    ? {
        method: String(evidence.method ?? recipe.request?.method ?? 'GET'),
        url: String(reqUrl),
        status: typeof evidence.status_code === 'number' ? evidence.status_code : null,
        bodySnippet: evidence.response_body_snippet ? String(evidence.response_body_snippet) : null,
      }
    : null

  const baseline: EvidenceView['baseline'] = recipe.baseline?.url
    ? {
        url: String(recipe.baseline.url),
        status: typeof evidence.baseline_status_code === 'number' ? evidence.baseline_status_code : null,
      }
    : null

  return {
    reproKind,
    reproText,
    assertDescription,
    assertReasons,
    request,
    baseline,
    judgeReasoning,
    tier,
  }
}

/** 从发现台账的 evaluation / repro 提炼结构化证据视图。 */
export function buildFindingEvidenceView(
  evaluation?: Record<string, unknown>,
  repro?: Record<string, unknown>,
): EvidenceView {
  const ev = asRecord(evaluation)
  const rp = asRecord(repro)
  const evidence = asRecord(ev.evidence)
  const tier = typeof ev.verification_tier === 'string' && ev.verification_tier ? ev.verification_tier : null
  const reasoning =
    typeof ev.judge_reasoning === 'string' && ev.judge_reasoning.trim() ? ev.judge_reasoning.trim() : null
  return parseEvidenceView(tier, reasoning, evidence, rp)
}

/** 从探索图的验证审计记录（及可选兜底配方）提炼结构化证据视图。 */
export function buildVerificationEvidenceView(
  verification?: Verification,
  fallbackRepro?: unknown,
): EvidenceView {
  const evidence = asRecord(verification?.evidence)
  const reproObj = asRecord(verification?.repro)
  const rp = Object.keys(reproObj).length > 0 ? reproObj : asRecord(fallbackRepro)
  const tier =
    typeof evidence.verification_tier === 'string' && evidence.verification_tier
      ? evidence.verification_tier
      : null
  const rawReasoning = evidence.reasoning ?? evidence.reason
  const reasoning = typeof rawReasoning === 'string' && rawReasoning.trim() ? rawReasoning.trim() : null
  return parseEvidenceView(tier, reasoning, evidence, rp)
}
