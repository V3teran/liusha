import { useEffect, useId, useState } from 'react'
import * as Dialog from '@radix-ui/react-dialog'
import { ExternalLink } from 'lucide-react'
import type { FindingRow } from '@/api/types'
import { JumpLinks } from '@/features/relations/TaskJumpLinks'
import { taskJumps } from '@/features/relations/taskJumps'
import { severityColorOf, severityLabel } from '@/lib/severity'
import { FINDING_STATUS_OPTIONS, findingStatusMeta } from './findingStatus'
import { fullTime } from '@/lib/format'
import { Badge } from '@/components/ui/Badge'
import { CopyButton } from '@/components/CopyButton'
import { useCopyToClipboard } from '@/hooks/useCopyToClipboard'
import { cn } from '@/lib/utils'
import { buildFindingEvidenceView, hasEvidenceContent, tierLabel } from '@/lib/evidence'
import { findingLocation } from './findingLocation'
import { Button } from '@/components/ui/Button'
import { Select } from '@/components/ui/Select'
import { sourceColor, sourceLabel } from '@/lib/source'
import { DialogClose } from '@/components/ui/DialogClose'
import { useReturnFocus } from '@/hooks/useReturnFocus'

interface FindingDrawerProps {
  open: boolean
  finding: FindingRow | null
  onOpenChange: (open: boolean) => void
  onSave: (payload: { id: string; status: string; severity: string; note: string }) => void
}

const SEVERITY_OPTIONS = ['critical', 'high', 'medium', 'low', 'info']


/**
 * FindingDrawer - 发现详情抽屉
 */
export function FindingDrawer({ open, finding, onOpenChange, onSave }: FindingDrawerProps) {
  const [status, setStatus] = useState('')
  const [severity, setSeverity] = useState('')
  const [note, setNote] = useState('')
  const fieldId = useId()
  const { copiedKey, copy } = useCopyToClipboard()
  // 钩子须在下方的提前返回之前调用
  const returnFocus = useReturnFocus(open)

  useEffect(() => {
    if (finding) {
      setStatus(finding.status)
      setSeverity(finding.severity)
      setNote(finding.triage_note || '')
    }
  }, [finding])

  if (!finding) return null

  const ev = buildFindingEvidenceView(finding.evaluation, finding.repro)
  const sevColor = severityColorOf(finding.severity)
  const location = findingLocation(finding)
  const changed = status !== finding.status || severity !== finding.severity || note !== (finding.triage_note || '')

  const handleSave = () => {
    onSave({ id: finding.id, status, severity, note })
  }

  return (
    <Dialog.Root open={open} onOpenChange={onOpenChange}>
      <Dialog.Portal>
        <Dialog.Overlay className="app-overlay" />
        <Dialog.Content
          className={cn(
            // 窄屏占满宽度（定宽会把左半截推出屏幕），sm 起是右侧定宽抽屉
            'tac-modal fixed inset-y-0 right-0 flex h-full w-full flex-col sm:max-w-[720px]',
            'border-border bg-surface shadow-2xl sm:rounded-l-2xl sm:border-l'
          )}
          onCloseAutoFocus={returnFocus}
        >
          {/* 头部 */}
          <div className="flex items-start justify-between gap-4 border-b border-border px-6 py-5">
            <div className="min-w-0 flex-1">
              <div className="mb-2 flex items-center gap-3">
                <Badge color={sevColor} size="md">
                  {severityLabel[finding.severity.toLowerCase()] || finding.severity}
                </Badge>
                <Badge
                  color={findingStatusMeta(finding.status).color}
                  size="md"
                  dot={false}
                >
                  {findingStatusMeta(finding.status).label}
                </Badge>
              </div>
              <Dialog.Title className="text-lg font-semibold text-text">
                {finding.summary}
              </Dialog.Title>
            </div>
            <DialogClose />
          </div>

          {/* 内容区域 */}
          <div className="flex-1 overflow-y-auto px-6 py-5">
            <div className="space-y-6">
              {/* 跳转：只看这个发现所属的任务、对话与探索图，探索图定位到坐实它的结果（规则见 taskJumps） */}
              {finding.task_id && (
                <section>
                  <h3 className="mb-3 text-sm font-semibold text-text">跳转</h3>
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
                <h3 className="mb-3 text-sm font-semibold text-text">基本信息</h3>
                <div className="space-y-2 rounded-lg border border-border bg-surface-2 p-4 text-sm">
                  <div className="flex items-start gap-3">
                    <span className="w-24 flex-shrink-0 text-text-secondary">地址</span>
                    <span
                      className={cn(
                        'min-w-0 flex-1 break-all font-mono text-xs',
                        location ? 'text-text' : 'text-text-tertiary',
                      )}
                    >
                      {location || '—'}
                    </span>
                  </div>
                  <div className="flex items-start gap-3">
                    <span className="w-24 flex-shrink-0 text-text-secondary">类型</span>
                    <span className="text-text">{finding.class_name}</span>
                  </div>
                  {finding.cwe && (
                    <div className="flex items-start gap-3">
                      <span className="w-24 flex-shrink-0 text-text-secondary">CWE</span>
                      {/* 编号链到 MITRE 的定义页：弱点的标准说明与修复参考 */}
                      <a
                        href={`https://cwe.mitre.org/data/definitions/${finding.cwe.replace('CWE-', '')}.html`}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="inline-flex items-center gap-1 font-mono text-xs text-text underline-offset-2 hover:text-accent hover:underline"
                      >
                        {finding.cwe}
                        <ExternalLink aria-hidden className="h-3 w-3" />
                        <span className="sr-only">（在新标签页打开 MITRE 定义）</span>
                      </a>
                    </div>
                  )}
                  <div className="flex items-start gap-3">
                    <span className="w-24 flex-shrink-0 text-text-secondary">来源</span>
                    <Badge color={sourceColor(finding.source)} size="sm" dot={false}>
                      {sourceLabel(finding.source)}
                    </Badge>
                  </div>
                  <div className="flex items-start gap-3">
                    <span className="w-24 flex-shrink-0 text-text-secondary">发现时间</span>
                    <span className="text-text-secondary">{fullTime(finding.created_at)}</span>
                  </div>
                </div>
              </section>

              {/* 危害：主张成立后的后果与影响面（evaluation.impact）——
                  业界漏洞报告「描述→危害→复现→证据→修复」结构的第二环；
                  LLM 未产出时不渲染占位。 */}
              {typeof finding.evaluation?.impact === 'string' && finding.evaluation.impact && (
                <section>
                  <h3 className="mb-3 text-sm font-semibold text-text">危害</h3>
                  <div className="rounded-lg border border-sev-high/30 bg-sev-high/5 p-4">
                    <p className="whitespace-pre-wrap text-sm leading-relaxed text-text">
                      {String(finding.evaluation.impact)}
                    </p>
                  </div>
                </section>
              )}

              {/* 修复建议（坐实主张随 remediation 落台账；无值不渲染） */}
              {finding.remediation?.trim() && (
                <section>
                  <h3 className="mb-3 text-sm font-semibold text-text">修复建议</h3>
                  <div className="rounded-lg border border-border bg-surface-2 p-4">
                    <p className="whitespace-pre-wrap text-sm leading-relaxed text-text">
                      {finding.remediation}
                    </p>
                  </div>
                </section>
              )}

              {/* 证据链三段式：复现过程 / 机器证据 / 评估理由——对齐报告标准结构
                  （过程可还原、证据可核验、结论可追溯）。 */}
              {hasEvidenceContent(ev) && (
                <section>
                  <div className="mb-3 flex items-center justify-between">
                    <h3 className="text-sm font-semibold text-text">证据链</h3>
                    {ev.tier && (
                      <Badge
                        size="sm"
                        dot={false}
                        color={ev.tier === 'full_gate' ? 'var(--status-success)' : 'var(--status-warning)'}
                      >
                        {tierLabel(ev.tier)}
                      </Badge>
                    )}
                  </div>
                  <div className="space-y-3">
                    {/* 复现过程：http 配方渲染可复制 curl 命令；steps 配方以自动换行段落渲染完整步骤 */}
                    {ev.reproText && (
                      <div className="rounded-lg border border-border bg-surface-2 p-4">
                        <div className="mb-2 flex items-center justify-between">
                          <span className="text-sm font-medium text-text">
                            {ev.reproKind === 'steps' ? '复现步骤' : '复现命令'}
                          </span>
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
                            对照基线：<span className="font-mono">{ev.baseline.url}</span>
                            {ev.baseline.status != null && `（HTTP ${ev.baseline.status}）`}——基线不带利用参数，
                            差分即漏洞特征
                          </p>
                        )}
                      </div>
                    )}

                    {/* 机器证据：断言明细 + 验证请求的响应 */}
                    {(ev.assertReasons.length > 0 || ev.request) && (
                      <div className="rounded-lg border border-border bg-surface-2 p-4">
                        <span className="mb-2 block text-sm font-medium text-text">机器证据</span>
                        {ev.request && (
                          <div className="mb-2 flex flex-wrap items-baseline gap-x-3 gap-y-1 font-mono text-xs">
                            <Badge size="sm" dot={false} color={ev.request.status === 200 ? 'var(--status-success)' : 'var(--status-warning)'}>
                              {ev.request.method} {ev.request.status ?? '—'}
                            </Badge>
                            <span className="break-all text-text">{ev.request.url}</span>
                          </div>
                        )}
                        {ev.request?.bodySnippet && (
                          <pre tabIndex={0} className="mb-2 overflow-x-auto rounded-lg bg-background p-3 text-xs leading-relaxed text-text-secondary">
                            {ev.request.bodySnippet}
                          </pre>
                        )}
                        {ev.assertReasons.length > 0 && (
                          <ul className="space-y-1">
                            {ev.assertReasons.map((r, i) => (
                              <li key={i} className="flex items-start gap-1.5 text-xs leading-relaxed text-text-secondary">
                                <span className="text-sev-info">▸</span>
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
                        <span className="mb-2 block text-sm font-medium text-text">评估理由</span>
                        <p className="whitespace-pre-wrap text-sm leading-relaxed text-text-secondary">
                          {ev.judgeReasoning}
                        </p>
                      </div>
                    )}
                  </div>
                </section>
              )}

              {/* 处置区域 */}
              <section>
                <h3 className="mb-3 text-sm font-semibold text-text">发现处置</h3>
                <div className="space-y-4 rounded-lg border border-border bg-surface-2 p-4">
                  <div>
                    <label htmlFor={`${fieldId}-status`} className="mb-2 block text-sm font-medium text-text">
                      状态
                    </label>
                    <Select
                      id={`${fieldId}-status`}
                      value={status}
                      onChange={(e) => setStatus(e.target.value)}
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
                    <label htmlFor={`${fieldId}-severity`} className="mb-2 block text-sm font-medium text-text">
                      严重度
                    </label>
                    <Select
                      id={`${fieldId}-severity`}
                      value={severity}
                      onChange={(e) => setSeverity(e.target.value)}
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
                    <label htmlFor={`${fieldId}-note`} className="mb-2 block text-sm font-medium text-text">
                      备注
                    </label>
                    <textarea
                      id={`${fieldId}-note`}
                      value={note}
                      onChange={(e) => setNote(e.target.value)}
                      rows={4}
                      placeholder="记录处置思路、修复方案或风险评估…"
                      className={cn(
                        'w-full resize-y rounded-lg border border-border bg-surface px-3 py-2',
                        'text-sm max-sm:text-base leading-relaxed text-text placeholder:text-text-tertiary',
                        'outline-none transition-[border-color,box-shadow] focus:border-accent focus:glow-accent'
                      )}
                    />
                  </div>
                </div>
              </section>
            </div>
          </div>

          {/* 底部操作栏 */}
          <div className="flex items-center justify-end gap-3 border-t border-border px-6 py-4">
            <Dialog.Close asChild>
              <Button variant="secondary">取消</Button>
            </Dialog.Close>
            <Button disabled={!changed} onClick={handleSave}>
              保存处置
            </Button>
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  )
}
