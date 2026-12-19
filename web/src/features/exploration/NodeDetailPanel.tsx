/**
 * 节点详情浮层：主文本突出 + 元信息属性行 + 结构化复现与验证证据 + 领域载荷 k/v。
 * 结果节点沿「假设 —generates→ 结果」回挂坐实它的验证记录，直接呈现完整复现过程
 * （steps 自动换行步骤 / http 可复制 curl 命令）、机器证据与评估理由。
 */

import { useState } from 'react'
import { ArrowUpRight, Ban, X } from 'lucide-react'
import { errorText } from '@/api/client'
import { Button } from '@/components/ui/Button'
import { SECTION_TITLE_CLASS } from '@/components/ui/control'
import { CopyButton } from '@/components/CopyButton'
import { useCopyToClipboard } from '@/hooks/useCopyToClipboard'
import { buildVerificationEvidenceView, hasEvidenceContent, tierLabel } from '@/lib/evidence'
import { fullTime, shortDuration } from '@/lib/format'
import { severityTextColor } from '@/lib/severity'
import { cn } from '@/lib/utils'
import type { GraphNode, Verification } from '@/api/explorationgraph'
import { priorityMeta } from './priority'
import {
  kindProfile,
  directionClosureText,
  leadHasSpec,
  leadMeta,
  nodeTitle,
  rejectionScope,
  resultClassLabel,
  stateMeta,
  inconclusiveDetail,
  verificationLabel,
  COMPLEXITY_META,
  OBSERVATION_CATEGORY_META,
  VERIFICATION_META,
  correctionText,
} from './kindTheme'
import { RejectActionDialog } from './RejectActionDialog'
import { LEAD_STATUS_LABEL, type LeadStatus } from './layout'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { ApprovalPanel } from '@/features/governance/ApprovalPanel'
import { useApproval } from '@/features/governance/useGovernanceQueries'

const SOURCE_LABELS: Record<string, string> = {
  user: '用户',
  planner: '规划者',
  executor: '执行者',
  evaluator: '评估者',
  monitor: '监察者',
}

/** 内容字段的展示名：契约固定字段给中文名，LLM 自由扩展字段按原键展示（如实）。 */
const CONTENT_FIELD_LABELS: Record<string, string> = {
  statement: '陈述',
  instruction: '指令',
  description: '描述',
  reasoning: '推理依据',
  category: '分类',
  repro: '复现配方',
  impact: '影响',
  suggestion: '建议',
  premise_overturned: '与前提不符',
  host: '主机线索',
  target: '目标指向',
}

/** 标量值的展示形：枚举字段按既有词表翻译，其余按原值。 */
function displayValue(key: string, v: unknown): string {
  if (key === 'category' && typeof v === 'string') {
    return OBSERVATION_CATEGORY_META[v] ?? v
  }
  return String(v)
}

/** 线索三样里的一行：标签加正文；这一样没写就不占行 */
function LeadRow({ label, text }: { label: string; text: string }) {
  if (!text) return null
  return (
    <div className="flex gap-2">
      <span className="w-9 flex-shrink-0 text-text-tertiary">{label}</span>
      <span className="break-words text-text">{text}</span>
    </div>
  )
}

/** 属性行里的一项：「标签 值」的行内文字，标签浅、值深，不装进药丸；要人留意的值（高优先级）另给颜色。 */
function MetaItem({ label, value, valueColor }: { label: string; value: string; valueColor?: string }) {
  return (
    <span className="text-xs">
      <span className="text-text-tertiary">{label}</span>{' '}
      <span className="font-medium text-text" style={valueColor ? { color: valueColor } : undefined}>
        {value}
      </span>
    </span>
  )
}

/** 否决方（动作 metadata.rejected_by：user / monitor） */
function rejectedBy(node: GraphNode): string {
  const meta = node.metadata
  if (meta && typeof meta === 'object' && 'rejected_by' in meta) {
    const by = (meta as { rejected_by?: unknown }).rejected_by
    if (typeof by === 'string') return by
  }
  return ''
}

/** 否决的说法：谁否决的、否决到哪一步（只否决这一步，还是连它跟进的线索一起）、为什么。 */
function rejectionText(node: GraphNode): string {
  const scope = rejectionScope(node) === 'lead' ? '，连它跟进的线索一起' : '，只否决这一步'
  return `否决（${SOURCE_LABELS[rejectedBy(node)] ?? '未知'}${scope}）：${node.state_reason}`
}

function contentRepro(node: GraphNode | undefined): unknown {
  if (!node?.content || typeof node.content !== 'object') return undefined
  return (node.content as Record<string, unknown>).repro
}

/**
 * 这条验证记录是不是没有复现就落定的无定论：机器预跑之前发现验证要做的一步人驳回过（记录的
 * phase 是 prerun、带着无定论的原因）。那时没有发出任何请求，配方里的请求不是机器证据。
 */
function settledBeforeReplay(v?: Verification): boolean {
  const e = v?.evidence
  if (!e || typeof e !== 'object') return false
  const r = e as Record<string, unknown>
  return r.phase === 'prerun' && typeof r.inconclusive_reason === 'string' && r.inconclusive_reason !== ''
}

export function NodeDetailPanel({
  node,
  verification,
  corroborationCount = 0,
  sourceHypothesis,
  corrector,
  direction,
  leadStatus,
  onSelectNode,
  onClose,
}: {
  node: GraphNode
  /** 线索此刻的状态（与卡片上的脚印同一推导，见 leadClaims）；不是线索时不传 */
  leadStatus?: LeadStatus
  verification?: Verification
  /** 被折叠为本结果佐证的再次确认次数（仅 result 节点有） */
  corroborationCount?: number
  /** 坐实本结果的来源假设节点（仅 result 节点有） */
  sourceHypothesis?: GraphNode
  /** 更正本事实的节点（仅被更正的事实观察有）：更晚的事实观察或已坐实的结果 */
  corrector?: GraphNode
  /** 动作所属的方向（挂在派生目标下的动作才有）：来路上紧挨着它的那一步 */
  direction?: GraphNode
  /** 选中同图的其他节点（如从结果跳往来源假设） */
  onSelectNode?: (id: string) => void
  onClose: () => void
}) {
  const profile = kindProfile(node.kind)
  const Icon = profile.icon
  const title = nodeTitle(node)
  const state = stateMeta(node.state)
  const verificationText = verificationLabel(node)
  const claimClass = resultClassLabel(node)
  const lead = leadMeta(node)
  const content = (node.content ?? {}) as Record<string, unknown>

  const fallbackRepro = node.kind === 'result' ? contentRepro(sourceHypothesis) : contentRepro(node)
  const ev = buildVerificationEvidenceView(verification, fallbackRepro)
  const hasStructuredEv = hasEvidenceContent(ev)
  const showVerification = Boolean(verification || (node.kind === 'result' && hasStructuredEv))
  const hideRawRepro = showVerification && ev.reproText !== null
  // 没有复现就落定的验证没有机器证据：配方里的请求没有发出，不按「机器证据」列出来，也没有验证
  // 时刻；原因已经写在上面那个说明框里，不再重复一遍
  const beforeReplay = settledBeforeReplay(verification)

  // 主文本已置顶展示，k/v 里跳过同值字段避免重复；已以结构化步骤/命令展示的 repro 不再平铺原始 JSON
  const contentEntries = Object.entries(content).filter(
    ([k, v]) => v != null && v !== '' && String(v) !== title && !(hideRawRepro && k === 'repro'),
  )
  const hasRichSections = Boolean(showVerification || lead || direction || sourceHypothesis || node.fact_corrected)
  const outcomeLabel = verification ? VERIFICATION_META[verification.outcome] : ''
  // 待执行或执行中的动作可由用户否决（任务已结束时后端 409，弹层内如实提示）。
  const rejectable = node.kind === 'action' && (node.state === 'open' || node.state === 'running')
  // 动作或假设最近一次审批：等人批准时就地批准 / 驳回，处理过的留作记录
  const approvalId = approvalOf(node)
  const [rejecting, setRejecting] = useState(false)
  const { copiedKey, copy } = useCopyToClipboard()

  return (
    <div className="absolute right-4 top-4 z-10 flex max-h-[calc(100%-2rem)] w-96 max-w-[calc(100%-2rem)] flex-col overflow-hidden rounded-xl border border-border bg-surface shadow-2xl">
      <div className="flex items-center gap-2 border-b border-border px-4 py-3">
        <Icon className="h-4 w-4 flex-shrink-0" style={{ color: profile.accent }} />
        <span className="text-sm font-semibold text-text">{profile.label}</span>
        {state && (
          <span className="inline-flex items-center gap-1 rounded bg-surface-2 px-1.5 py-0.5 text-xs text-text-secondary">
            <span className={cn('h-1.5 w-1.5 rounded-full', state.dotClass)} />
            {state.label}
          </span>
        )}
        <button
          onClick={onClose}
          className="ml-auto rounded p-1 text-text-tertiary transition-colors hover:bg-surface-2 hover:text-text"
          aria-label="关闭详情"
          title="关闭"
        >
          <X className="h-4 w-4" />
        </button>
      </div>

      <div role="region" aria-label="节点详情" tabIndex={0} className="flex-1 space-y-4 overflow-y-auto px-4 py-3">
        {title && <p className="whitespace-pre-wrap break-words text-sm leading-relaxed text-text">{title}</p>}

        <div className="flex flex-wrap gap-x-3 gap-y-1">
          {claimClass && <MetaItem label="类型" value={claimClass} />}
          {node.urgent && <MetaItem label="派发" value="加急" />}
          {priorityMeta(node.priority) && (
            <MetaItem
              label="优先级"
              value={`${priorityMeta(node.priority)!.code} ${priorityMeta(node.priority)!.label}`}
              valueColor={node.priority === 'critical' || node.priority === 'high' ? severityTextColor(node.priority) : undefined}
            />
          )}
          {node.complexity && COMPLEXITY_META[node.complexity] && (
            <MetaItem label="复杂度" value={COMPLEXITY_META[node.complexity]} />
          )}
          {verificationText && !showVerification && <MetaItem label="验证" value={verificationText} />}
          {ev.tier && <MetaItem label="档位" value={tierLabel(ev.tier)} />}
          {corroborationCount > 0 && <MetaItem label="佐证" value={`另有 ${corroborationCount} 次确认`} />}
          {lead && <MetaItem label="线索" value={LEAD_STATUS_LABEL[leadStatus ?? (lead.closed ? 'closed' : 'idle')]} />}
          <MetaItem label="来源" value={SOURCE_LABELS[node.source_type] ?? node.source_type} />
          <MetaItem label="创建" value={fullTime(node.created_at)} />
        </div>

        {rejectable && (
          <Button variant="danger" size="sm" onClick={() => setRejecting(true)}>
            <Ban />
            否决动作
          </Button>
        )}

        {approvalId && <NodeApproval id={approvalId} />}

        {node.kind === 'action' && node.state_reason && (
          <section className="rounded-lg border border-border bg-background px-3 py-2 text-xs text-text-secondary">
            <div className="whitespace-pre-line break-words">{node.state === 'rejected' ? rejectionText(node) : `原因：${node.state_reason}`}</div>
          </section>
        )}

        {node.kind === 'objective' && node.direction_closed && (
          <section className="rounded-lg border border-border bg-background px-3 py-2 text-xs text-text-secondary">
            {/* 方向的关闭是规划者的判断，不按告警色显示 */}
            <div className="whitespace-pre-line break-words">{`关闭：${directionClosureText(node)}`}</div>
          </section>
        )}

        {direction && (
          <section className="rounded-lg border border-border bg-background px-3 py-2 text-xs text-text-secondary">
            <div className="break-words">所属方向：{nodeTitle(direction)}</div>
          </section>
        )}

        {sourceHypothesis && (
          <section className="rounded-lg border border-border bg-background px-3 py-2 text-xs text-text-secondary">
            {(() => {
              const hypTitle = nodeTitle(sourceHypothesis)
              const label = hypTitle && hypTitle !== title ? `来源假设：${hypTitle}` : '查看来源假设（含执行推理依据）'
              return onSelectNode ? (
                <button
                  type="button"
                  onClick={() => onSelectNode(sourceHypothesis.id)}
                  className="flex w-full items-center gap-1.5 text-left transition-colors hover:text-text"
                >
                  <span className="min-w-0 flex-1 truncate">{label}</span>
                  <ArrowUpRight aria-hidden className="h-3.5 w-3.5 flex-shrink-0 text-text-tertiary" />
                </button>
              ) : (
                <div className="truncate">{label}</div>
              )
            })()}
          </section>
        )}

        {node.fact_corrected && (
          <section
            aria-label="更正"
            className="space-y-1 rounded-lg border border-border bg-background px-3 py-2 text-xs text-text-secondary"
          >
            {/* 事实的更正是规划者的裁定：旧陈述留在图上，不再作依据。不按告警色显示 */}
            {correctionText(node) && (
              <div className="whitespace-pre-line break-words">已被更正：{correctionText(node)}</div>
            )}
            {corrector && (() => {
              const label = `更正依据：${nodeTitle(corrector)}`
              return onSelectNode ? (
                <button
                  type="button"
                  onClick={() => onSelectNode(corrector.id)}
                  className="flex w-full items-center gap-1.5 text-left transition-colors hover:text-text"
                >
                  <span className="min-w-0 flex-1 truncate">{label}</span>
                  <ArrowUpRight aria-hidden className="h-3.5 w-3.5 flex-shrink-0 text-text-tertiary" />
                </button>
              ) : (
                <div className="truncate">{label}</div>
              )
            })()}
          </section>
        )}

        {lead && leadHasSpec(lead.spec) && (
          <section
            aria-label="线索"
            className="space-y-1 rounded-lg border border-border bg-background px-3 py-2 text-xs text-text-secondary"
          >
            <LeadRow label="下一步" text={lead.spec.next} />
            <LeadRow label="要弄清" text={lead.spec.question} />
            <LeadRow label="能换来" text={lead.spec.potential} />
          </section>
        )}

        {lead?.closed && lead.detail && (
          <section className="rounded-lg border border-border bg-background px-3 py-2 text-xs text-text-secondary">
            <div className="whitespace-pre-line break-words">线索已关闭（{lead.detail}）</div>
          </section>
        )}

        {showVerification && (
          <section className="space-y-3">
            <h2 className={cn(SECTION_TITLE_CLASS, 'flex items-center gap-2')}>
              复现与验证
              {verification && (
                // 结论与全站的状态同一写法：色点加同色的词；没有结论的是中性的点
                <span
                  className="inline-flex items-center gap-1.5"
                  style={{
                    color:
                      verification.outcome === 'confirmed'
                        ? 'var(--status-success)'
                        : verification.outcome === 'refuted'
                          ? 'var(--status-error)'
                          : 'var(--text-secondary)',
                  }}
                >
                  <i
                    aria-hidden
                    className={cn('h-1.5 w-1.5 rounded-full', verification.outcome === 'inconclusive' && 'bg-status-neutral')}
                    style={verification.outcome === 'inconclusive' ? undefined : { background: 'currentColor' }}
                  />
                  {outcomeLabel}
                </span>
              )}
            </h2>

            {ev.reproText && (
              <div className="rounded-lg border border-border bg-surface-2 p-3">
                <div className="mb-1.5 flex items-center justify-between gap-2">
                  <span className="text-xs font-medium text-text">
                    {ev.reproKind === 'steps' ? '复现步骤' : '复现命令'}
                  </span>
                  <CopyButton
                    copied={copiedKey === 'repro'}
                    onClick={() => copy('repro', ev.reproText!)}
                    size="sm"
                  />
                </div>
                {ev.reproKind === 'steps' ? (
                  <div className="whitespace-pre-wrap break-words rounded-lg bg-background p-3 text-xs leading-relaxed text-text">
                    {ev.reproText}
                  </div>
                ) : (
                  <pre
                    tabIndex={0}
                    aria-label="复现命令"
                    className="max-h-40 overflow-auto rounded-lg bg-background p-3 font-mono text-2xs leading-relaxed text-text"
                  >
                    {ev.reproText}
                  </pre>
                )}
                {ev.assertDescription && (
                  <p className="mt-2 whitespace-pre-wrap break-words text-xs leading-relaxed text-text-tertiary">
                    坐实判据：{ev.assertDescription}
                  </p>
                )}
                {ev.baseline && (
                  <p className="mt-2 wrap-anywhere text-xs text-text-tertiary">
                    对照基线：<span className="font-mono">{ev.baseline.url}</span>
                    {ev.baseline.status != null && `（HTTP ${ev.baseline.status}）`}
                  </p>
                )}
              </div>
            )}

            {/* 没有结论的验证写明为什么：人驳回了验证要做的一步、评估环节没跑通（标题旁标着无定论） */}
            {node.verification_status === 'inconclusive' && (
              <div className="rounded-lg border border-border bg-surface-2 p-3">
                <span className="mb-1 block text-xs font-medium text-text">{verificationText}</span>
                {inconclusiveDetail(node) && (
                  <p className="whitespace-pre-wrap break-words text-xs leading-relaxed text-text-secondary">
                    {inconclusiveDetail(node)}
                  </p>
                )}
              </div>
            )}

            {ev.judgeReasoning && !beforeReplay && (
              <div className="rounded-lg border border-border bg-surface-2 p-3">
                <span className="mb-1 block text-xs font-medium text-text">评估理由</span>
                <p className="whitespace-pre-wrap break-words text-xs leading-relaxed text-text-secondary">
                  {ev.judgeReasoning}
                </p>
              </div>
            )}

            {!beforeReplay && (ev.request || ev.assertReasons.length > 0) && (
              <div className="rounded-lg border border-border bg-surface-2 p-3">
                <span className="mb-1.5 block text-xs font-medium text-text">机器证据</span>
                {ev.request && (
                  <div className="mb-2 flex flex-wrap items-baseline gap-x-2 gap-y-1 font-mono text-2xs">
                    <span className="rounded bg-background px-1.5 py-0.5 text-text">
                      {ev.request.method} {ev.request.status ?? '—'}
                    </span>
                    <span className="wrap-anywhere text-text-secondary">{ev.request.url}</span>
                  </div>
                )}
                {ev.request?.bodySnippet && (
                  <pre
                    tabIndex={0}
                    aria-label="响应片段"
                    className="mb-2 max-h-32 overflow-auto rounded-lg bg-background p-2 font-mono text-2xs leading-relaxed text-text-secondary"
                  >
                    {ev.request.bodySnippet}
                  </pre>
                )}
                {ev.assertReasons.length > 0 && (
                  <ul className="list-disc space-y-1 pl-4">
                    {ev.assertReasons.map((r, i) => (
                      <li key={i} className="wrap-anywhere font-mono text-2xs leading-relaxed text-text-secondary">
                        {r}
                      </li>
                    ))}
                  </ul>
                )}
              </div>
            )}

            {verification && !beforeReplay && (
              <div className="space-y-1 text-xs text-text-secondary">
                <div>
                  验证时刻：<span className="tabular-nums">{fullTime(verification.created_at)}</span>
                </div>
                {verification.duration_ms > 0 && <div>复现耗时：{shortDuration(verification.duration_ms)}</div>}
              </div>
            )}

            {verification?.evidence != null && (
              <details className="rounded-lg border border-border bg-background px-3 py-2">
                <summary className="cursor-pointer select-none text-xs text-text-tertiary hover:text-text">
                  原始验证记录
                </summary>
                <pre
                  tabIndex={0}
                  aria-label="原始验证记录"
                  className="mt-2 max-h-48 overflow-auto whitespace-pre-wrap wrap-anywhere rounded-lg bg-background p-2 font-mono text-2xs leading-relaxed text-text"
                >
                  {typeof verification.evidence === 'string'
                    ? verification.evidence
                    : JSON.stringify(verification.evidence, null, 2)}
                </pre>
              </details>
            )}
          </section>
        )}

        {(contentEntries.length > 0 || !hasRichSections) && (
          <section>
            <h2 className={cn(SECTION_TITLE_CLASS, 'mb-2')}>内容</h2>
            {contentEntries.length === 0 ? (
              <p className="text-xs text-text-tertiary">（无其他字段）</p>
            ) : (
              <dl className="space-y-2">
                {contentEntries.map(([k, v]) => (
                  <div key={k}>
                    <dt className="text-xs text-text-tertiary">{CONTENT_FIELD_LABELS[k] ?? k}</dt>
                    <dd className="text-xs text-text">
                      {typeof v === 'object' ? (
                        // 可滚动区域须能用键盘聚焦滚动（WCAG 2.1.1）
                        <pre
                          tabIndex={0}
                          aria-label={CONTENT_FIELD_LABELS[k] ?? k}
                          className="mt-0.5 max-h-40 overflow-auto whitespace-pre-wrap wrap-anywhere rounded-lg bg-background p-2 font-mono text-2xs leading-relaxed"
                        >
                          {JSON.stringify(v, null, 2)}
                        </pre>
                      ) : (
                        <span className="whitespace-pre-wrap break-words">{displayValue(k, v)}</span>
                      )}
                    </dd>
                  </div>
                ))}
              </dl>
            )}
          </section>
        )}
      </div>
      {rejecting && <RejectActionDialog action={node} onOpenChange={(o) => !o && setRejecting(false)} />}
    </div>
  )
}

/** 节点最近一次审批的 ID（发起审批时写在节点上）。 */
function approvalOf(node: GraphNode): string | undefined {
  const md = node.metadata as { approval_id?: unknown } | null | undefined
  return typeof md?.approval_id === 'string' && md.approval_id ? md.approval_id : undefined
}

function NodeApproval({ id }: { id: string }) {
  const q = useApproval(id)
  return (
    <section aria-label="审批" className="rounded-lg border border-border bg-background px-3 py-2">
      <h2 className={cn(SECTION_TITLE_CLASS, 'mb-1.5')}>审批</h2>
      {q.isLoading ? (
        <LoadingState className="py-3" />
      ) : q.isError || !q.data ? (
        <ErrorState className="py-6" message={errorText(q.error, '读取审批失败')} onRetry={() => void q.refetch()} />
      ) : (
        <ApprovalPanel approval={q.data} />
      )}
    </section>
  )
}
