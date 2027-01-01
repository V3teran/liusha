import { useId, useRef, useState } from 'react'
import * as Dialog from '@radix-ui/react-dialog'
import { ExternalLink, Loader2 } from 'lucide-react'
import type { FindingRow } from '@/api/types'
import { JumpLinks } from '@/features/relations/TaskJumpLinks'
import { taskJumps } from '@/features/relations/taskJumps'
import { severityColorOf, severityLabel, severityTextColor } from '@/lib/severity'
import { FINDING_STATUS_OPTIONS, findingStatusMeta } from './findingStatus'
import { fullTime } from '@/lib/format'
import { CopyButton } from '@/components/CopyButton'
import { useCopyToClipboard } from '@/hooks/useCopyToClipboard'
import { cn } from '@/lib/utils'
import { buildFindingEvidenceView, hasEvidenceContent, tierLabel } from '@/lib/evidence'
import { findingLocation } from './findingLocation'
import { Button } from '@/components/ui/Button'
import { Select } from '@/components/ui/Select'
import { FIELD_LABEL_CLASS, SECTION_TITLE_CLASS, TEXTAREA_CLASS } from '@/components/ui/control'
import { methodColor, statusColor } from '@/features/traffic/httpStatus'
import { sourceColor, sourceLabel } from '@/lib/source'
import { DialogClose } from '@/components/ui/DialogClose'
import { useReturnFocus } from '@/hooks/useReturnFocus'
import { errorText } from '@/api/client'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { InlineError } from '@/components/ui/InlineError'
import { toast } from '@/components/ui/toast'
import type { Triage } from './useFindingQueries'

interface FindingDrawerProps {
  open: boolean
  finding: FindingRow | null
  onOpenChange: (open: boolean) => void
  detailError?: string
  onRetry?: () => void
  saving?: boolean
  onSave: (payload: Triage) => Promise<FindingRow> | void
}

const SEVERITY_OPTIONS = ['critical', 'high', 'medium', 'low', 'info']


/**
 * FindingDrawer - 发现详情抽屉
 */
export function FindingDrawer({ open, finding, onOpenChange, ...props }: FindingDrawerProps) {
  const returnFocus = useReturnFocus(open)
  return (
    <Dialog.Root open={open} onOpenChange={onOpenChange}>
      <Dialog.Portal>
        <Dialog.Overlay className="app-overlay" />
        <Dialog.Content
          className={cn(
            // 窄屏占满宽度（定宽会把左半截推出屏幕），sm 起是右侧定宽抽屉：贴边不圆角，一道左描边与页面分界
            'tac-modal fixed inset-y-0 right-0 flex h-full w-full flex-col bg-surface shadow-2xl sm:max-w-[720px] sm:border-l sm:border-border',
          )}
          onCloseAutoFocus={returnFocus}
        >
          {finding ? (
            <FindingContent key={finding.id} finding={finding} {...props} />
          ) : (
            <>
              <div className="flex items-center justify-between border-b border-border px-5 py-4">
                <Dialog.Title className="text-base font-semibold text-text">发现详情</Dialog.Title>
                <Dialog.Description className="sr-only">发现详情与处置</Dialog.Description>
                <DialogClose />
              </div>
              <div className="min-h-0 flex-1 overflow-y-auto" tabIndex={0}>
                {props.detailError ? (
                  <ErrorState message={props.detailError} onRetry={props.onRetry} />
                ) : (
                  <LoadingState />
                )}
              </div>
            </>
          )}
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  )
}

type ContentProps = Omit<FindingDrawerProps, 'open' | 'onOpenChange' | 'finding'> & { finding: FindingRow }

function FindingContent({ finding, onSave, saving, detailError, onRetry }: ContentProps) {
  const fieldId = useId()
  const { copiedKey, copy } = useCopyToClipboard()
  const ev = buildFindingEvidenceView(finding.evaluation, finding.repro)
  const sevColor = severityColorOf(finding.severity)
  const location = findingLocation(finding)
  // 只保存手改的字段。列表换成详情时，没改的跟随服务端，换条目则由 key 重置。
  const [draft, setDraft] = useState<Partial<Omit<Triage, 'finding'>>>({})
  const actionsRef = useRef<HTMLDivElement>(null)
  const [saveError, setSaveError] = useState('')
  const status = draft.status ?? finding.status
  const severity = draft.severity ?? finding.severity
  const note = draft.note ?? finding.triage_note ?? ''
  const changed = status !== finding.status || severity !== finding.severity || note !== (finding.triage_note ?? '')

  const handleSave = async () => {
    if (saving || !changed) return
    setSaveError('')
    try {
      await onSave({ finding, status, severity, note })
      if (actionsRef.current) setDraft({})
    } catch (err) {
      // 抽屉关闭或换了记录，原表单已卸载，改用通知交代是哪条没存上。
      if (actionsRef.current) setSaveError(errorText(err, '处置保存失败，请重试'))
      else toast.error(`发现 #${finding.seq} 处置保存失败：${errorText(err, '请重试')}`)
    }
  }

  return (
    <>
      {/* 头部：严重度、状态与列表同一写法（色点加同色文字），来源同色文字 */}
      <div className="flex items-start justify-between gap-4 border-b border-border px-5 py-4">
        <div className="min-w-0 flex-1">
          <div className="mb-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs">
            <span className="inline-flex items-center gap-1.5" style={{ color: severityTextColor(finding.severity) }}>
              <i aria-hidden className="h-1.5 w-1.5 rounded-full" style={{ background: sevColor }} />
              {severityLabel[finding.severity.toLowerCase()] || finding.severity}
            </span>
            <span
              className="inline-flex items-center gap-1.5"
              style={{ color: findingStatusMeta(finding.status).color }}
            >
              <i aria-hidden className="h-1.5 w-1.5 rounded-full" style={{ background: findingStatusMeta(finding.status).color }} />
              {findingStatusMeta(finding.status).label}
            </span>
          </div>
          <Dialog.Title className="break-words text-base font-semibold leading-snug text-text">
            {finding.summary}
          </Dialog.Title>
          <Dialog.Description className="sr-only">发现详情与处置</Dialog.Description>
        </div>
        <DialogClose />
      </div>

      {/* 内容区域 */}
      <div className="min-h-0 flex-1 overflow-y-auto px-5 py-4" tabIndex={0}>
        {detailError && <ErrorState message={detailError} onRetry={onRetry} className="py-4" />}
        <div className="space-y-6">
          {/* 跳转：只看这个发现所属的任务、对话与探索图，探索图定位到坐实它的结果（规则见 taskJumps） */}
          {finding.task_id && (
            <section>
              <h3 className={cn(SECTION_TITLE_CLASS, 'mb-2')}>跳转</h3>
              <JumpLinks
                jumps={taskJumps(
                  {
                    taskId: finding.task_id,
                    conversationId: finding.conversation_id ?? '',
                    source: finding.source ?? '',
                    from: 'task',
                    explorationNode: finding.result_node_id,
                  },
                  ['task', 'conversation', 'exploration'],
                )}
              />
            </section>
          )}

          {/* 基本信息 */}
          <section>
            <h3 className={cn(SECTION_TITLE_CLASS, 'mb-2')}>基本信息</h3>
            <dl className="grid grid-cols-[84px_1fr] items-baseline gap-x-3 gap-y-2 rounded-lg border border-border bg-surface-2 p-4 text-sm">
              <dt className={FIELD_LABEL_CLASS}>地址</dt>
              <dd className={cn('min-w-0 wrap-anywhere font-mono', location ? 'text-text' : 'text-text-tertiary')}>
                {location || '—'}
              </dd>
              <dt className={FIELD_LABEL_CLASS}>类型</dt>
              <dd className="text-text">{finding.class_name}</dd>
              {finding.cwe && (
                <>
                  <dt className={FIELD_LABEL_CLASS}>CWE</dt>
                  {/* 编号链到 MITRE 的定义页：弱点的标准说明与修复参考 */}
                  <dd>
                    <a
                      href={`https://cwe.mitre.org/data/definitions/${finding.cwe.replace('CWE-', '')}.html`}
                      target="_blank"
                      rel="noopener noreferrer"
                      className="inline-flex items-center gap-1 font-mono text-text underline-offset-2 hover:text-accent hover:underline"
                    >
                      {finding.cwe}
                      <ExternalLink aria-hidden className="h-3 w-3" />
                      <span className="sr-only">（在新标签页打开 MITRE 定义）</span>
                    </a>
                  </dd>
                </>
              )}
              <dt className={FIELD_LABEL_CLASS}>来源</dt>
              <dd style={{ color: sourceColor(finding.source) }}>{sourceLabel(finding.source)}</dd>
              <dt className={FIELD_LABEL_CLASS}>发现时间</dt>
              <dd className="tabular-nums text-text">{fullTime(finding.created_at)}</dd>
            </dl>
          </section>

          {/* 危害：主张成立后的后果与影响面（evaluation.impact）——
              业界漏洞报告「描述→危害→复现→证据→修复」结构的第二环；
              LLM 未产出时不渲染占位。框体是中性的：严重度已在头部说明，不随等级给整段文字铺色。 */}
          {typeof finding.evaluation?.impact === 'string' && finding.evaluation.impact && (
            <section>
              <h3 className={cn(SECTION_TITLE_CLASS, 'mb-2')}>危害</h3>
              <div className="rounded-lg border border-border bg-surface-2 p-4">
                <p className="whitespace-pre-wrap break-words text-sm leading-relaxed text-text">
                  {String(finding.evaluation.impact)}
                </p>
              </div>
            </section>
          )}

          {/* 修复建议（坐实主张随 remediation 落台账；无值不渲染） */}
          {finding.remediation?.trim() && (
            <section>
              <h3 className={cn(SECTION_TITLE_CLASS, 'mb-2')}>修复建议</h3>
              <div className="rounded-lg border border-border bg-surface-2 p-4">
                <p className="whitespace-pre-wrap break-words text-sm leading-relaxed text-text">
                  {finding.remediation}
                </p>
              </div>
            </section>
          )}

          {/* 证据链三段式：复现过程 / 机器证据 / 评估理由——对齐报告标准结构
              （过程可还原、证据可核验、结论可追溯）。 */}
          {hasEvidenceContent(ev) && (
            <section>
              <div className="mb-2 flex items-center justify-between gap-3">
                <h3 className={SECTION_TITLE_CLASS}>证据链</h3>
                {ev.tier && (
                  <span
                    className="inline-flex items-center gap-1.5 text-xs"
                    style={{ color: `var(--${ev.tier === 'full_gate' ? 'status-success' : 'status-warning'})` }}
                  >
                    <i
                      aria-hidden
                      className="h-1.5 w-1.5 rounded-full"
                      style={{ background: `var(--${ev.tier === 'full_gate' ? 'status-success' : 'status-warning'})` }}
                    />
                    {tierLabel(ev.tier)}
                  </span>
                )}
              </div>
              <div className="space-y-3">
                {/* 复现过程：http 配方渲染可复制 curl 命令；steps 配方以自动换行段落渲染完整步骤 */}
                {ev.reproText && (
                  <div className="rounded-lg border border-border bg-surface-2 p-4">
                    <div className="mb-2 flex items-center justify-between">
                      <h4 className="text-sm font-medium text-text">
                        {ev.reproKind === 'steps' ? '复现步骤' : '复现命令'}
                      </h4>
                      <CopyButton
                        copied={copiedKey === 'repro'}
                        onClick={() => copy('repro', ev.reproText!)}
                        size="sm"
                      />
                    </div>
                    {ev.reproKind === 'steps' ? (
                      <div className="whitespace-pre-wrap break-words rounded-lg bg-background p-3 text-sm leading-relaxed text-text">
                        {ev.reproText}
                      </div>
                    ) : (
                      <pre tabIndex={0} className="overflow-x-auto rounded-lg bg-background p-3 text-xs leading-relaxed text-text">
                        {ev.reproText}
                      </pre>
                    )}
                    {ev.assertDescription && (
                      <p className="mt-2 whitespace-pre-wrap break-words text-xs leading-relaxed text-text-tertiary">
                        坐实判据：{ev.assertDescription}
                      </p>
                    )}
                    {ev.baseline && (
                      <p className="mt-2 text-xs text-text-tertiary">
                        对照基线：<span className="wrap-anywhere font-mono">{ev.baseline.url}</span>
                        {ev.baseline.status != null && `（HTTP ${ev.baseline.status}）`}——基线不带利用参数，
                        差分即漏洞特征
                      </p>
                    )}
                  </div>
                )}

                {/* 机器证据：断言明细 + 验证请求的响应 */}
                {(ev.assertReasons.length > 0 || ev.request) && (
                  <div className="rounded-lg border border-border bg-surface-2 p-4">
                    <h4 className="mb-2 text-sm font-medium text-text">机器证据</h4>
                    {ev.request && (
                      // 验证请求的方法与状态码：复用流量列表的语义配色
                      <div className="mb-2 flex flex-wrap items-baseline gap-x-2 gap-y-1 font-mono text-xs">
                        <span className="font-medium" style={{ color: methodColor(ev.request.method) }}>{ev.request.method}</span>
                        <span
                          className="font-medium tabular-nums"
                          style={ev.request.status != null ? { color: statusColor(ev.request.status) } : undefined}
                        >
                          {ev.request.status ?? '—'}
                        </span>
                        <span className="wrap-anywhere text-text">{ev.request.url}</span>
                      </div>
                    )}
                    {ev.request?.bodySnippet && (
                      <pre tabIndex={0} className="mb-2 overflow-x-auto rounded-lg bg-background p-3 text-xs leading-relaxed text-text-secondary">
                        {ev.request.bodySnippet}
                      </pre>
                    )}
                    {ev.assertReasons.length > 0 && (
                      <ul className="list-disc space-y-1 pl-4">
                        {ev.assertReasons.map((r, i) => (
                          <li key={i} className="text-xs leading-relaxed text-text-secondary">
                            <span className="font-mono">{r}</span>
                          </li>
                        ))}
                      </ul>
                    )}
                  </div>
                )}

                {/* 评估理由：为什么判定成立（LLM 终判理由，引用亲见差分） */}
                {ev.judgeReasoning && (
                  <div className="rounded-lg border border-border bg-surface-2 p-4">
                    <h4 className="mb-2 text-sm font-medium text-text">评估理由</h4>
                    <p className="whitespace-pre-wrap break-words text-sm leading-relaxed text-text-secondary">
                      {ev.judgeReasoning}
                    </p>
                  </div>
                )}
              </div>
            </section>
          )}

          {/* 处置区域 */}
          <section>
            <h3 className={cn(SECTION_TITLE_CLASS, 'mb-2')}>发现处置</h3>
            <div className="space-y-4 rounded-lg border border-border bg-surface-2 p-4">
              <div>
                <label htmlFor={`${fieldId}-status`} className={cn(FIELD_LABEL_CLASS, 'mb-1.5 block')}>
                  状态
                </label>
                <Select
                  id={`${fieldId}-status`}
                  value={status}
                  disabled={saving}
                  onChange={(e) => setDraft({ ...draft, status: e.target.value })}
                  className="w-full"
                >
                  {FINDING_STATUS_OPTIONS.map((opt) => (
                    <option key={opt.value} value={opt.value}>
                      {opt.label}
                    </option>
                  ))}
                </Select>
              </div>

              <div>
                <label htmlFor={`${fieldId}-severity`} className={cn(FIELD_LABEL_CLASS, 'mb-1.5 block')}>
                  严重度
                </label>
                <Select
                  id={`${fieldId}-severity`}
                  value={severity}
                  disabled={saving}
                  onChange={(e) => setDraft({ ...draft, severity: e.target.value })}
                  className="w-full"
                >
                  {SEVERITY_OPTIONS.map((sev) => (
                    <option key={sev} value={sev}>
                      {severityLabel[sev] || sev}
                    </option>
                  ))}
                </Select>
              </div>

              <div>
                <label htmlFor={`${fieldId}-note`} className={cn(FIELD_LABEL_CLASS, 'mb-1.5 block')}>
                  备注
                </label>
                <textarea
                  id={`${fieldId}-note`}
                  value={note}
                  disabled={saving}
                  onChange={(e) => setDraft({ ...draft, note: e.target.value })}
                  rows={4}
                  placeholder="记录处置思路、修复方案或风险评估…"
                  className={cn(TEXTAREA_CLASS, 'resize-y')}
                />
              </div>
            </div>
          </section>
        </div>
      </div>

      {/* 底部操作栏 */}
      <div ref={actionsRef} className="flex flex-wrap items-center justify-end gap-2 border-t border-border bg-surface-2 px-5 py-3">
        {saveError && <InlineError className="mr-auto">{saveError}</InlineError>}
        <Dialog.Close asChild>
          <Button variant="secondary">取消</Button>
        </Dialog.Close>
        <Button disabled={saving || !changed} aria-busy={saving} onClick={handleSave}>
          {saving && <Loader2 aria-hidden className="motion-safe:animate-spin" />}
          保存处置
        </Button>
      </div>
    </>
  )
}
