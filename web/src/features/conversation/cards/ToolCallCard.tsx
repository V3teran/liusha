import { ChevronRight, Loader2, CheckCircle2, XCircle, MinusCircle } from 'lucide-react'
import { shortDuration } from '@/lib/format'
import { cn } from '@/lib/utils'

/** 与调用配对的结果。 */
export interface ToolResultInfo {
  text: string
  durationMs: number
  err: string
  suspended?: boolean
}

interface ToolCallCardProps {
  tool: string
  args: string
  /** 左侧色条的颜色：取所属智能体的身份色。它所在的卡已经表明是谁调的，卡内不再重复身份标签 */
  accent?: string
  running?: boolean // 执行中：已发 tool_call 未见配对 tool_result（任务活跃时）
  result?: ToolResultInfo // 已配对的结果；与 running 互斥
  /** 展开状态由时间线持有：这一轮从在途变成已出终稿时卡片会换位置重挂，本地状态会丢 */
  open: boolean
  onToggle: () => void
}

/** JSON 按缩进排开，其余原样。 */
function pretty(raw: string): string {
  if (!raw) return ''
  try {
    return JSON.stringify(JSON.parse(raw), null, 2)
  } catch {
    return raw
  }
}

function resultPreview(r: ToolResultInfo): string {
  const s = (r.err || r.text || '').replace(/\s+/g, ' ').trim()
  return s.length > 120 ? s.slice(0, 120) + '…' : s
}

// 时间线事件里的参数与输出超过 4000 字时，开头与结尾各留一段、中间写明省了多少（服务端写下的记号）。
// 这里展示的是预览；完整的一份在工具调用记录里。带记号的就是被截过的，标题上写明。
const TRUNCATED = /…（中间省略 \d+ 字）…/
const previewNote = (text: string) => (TRUNCATED.test(text) ? ' · 已截断预览' : '')

/**
 * 一次工具调用：调用与它的结果同一张卡，收起时一行（状态、工具名、耗时、结果预览），展开看参数与
 * 输出。配不上调用的结果（调用事件没落库）也用这张卡，只是没有参数。
 */
export function ToolCallCard({ tool, args, accent, running, result, open, onToggle }: ToolCallCardProps) {
  const prettyArgs = pretty(args)
  const hasArgs = !!prettyArgs && prettyArgs !== '{}'
  const suspended = result?.suspended === true
  const failed = !suspended && !!result?.err
  const success = result && !suspended && !failed
  const missingResult = !running && !result

  return (
    <div
      data-card="tool-call"
      data-running={!!running}
      data-error={failed}
    >
      {/* 卡片头部：可点击展开/折叠 */}
      <button
        type="button"
        onClick={onToggle}
        aria-expanded={open}
        style={accent ? { borderLeftColor: accent } : undefined}
        className={cn(
          'group/tool inline-flex w-full items-center gap-2 rounded-lg border-l-2 border-r border-y',
          'bg-surface px-3 py-2 text-sm text-text',
          'transition-colors duration-(--duration-fast)',
          failed
            ? 'border-r-status-error border-y-status-error bg-status-error/5 hover:bg-status-error/10'
            : 'border-r-border border-y-border hover:bg-surface-2',
          !accent && 'border-l-accent/30',
        )}
      >
        {/* 展开指示器 */}
        <ChevronRight
          className={cn(
            'h-3.5 w-3.5 flex-shrink-0 text-text-tertiary transition-transform duration-(--duration-fast)',
            open && 'rotate-90'
          )}
        />

        {/* 状态指示器 */}
        {running ? (
          <Loader2
            className="h-4 w-4 flex-shrink-0 animate-spin text-accent"
            aria-label="执行中"
          />
        ) : failed ? (
          <XCircle
            className="h-4 w-4 flex-shrink-0 text-status-error"
            aria-label="执行失败"
          />
        ) : success ? (
          <CheckCircle2
            className="h-4 w-4 flex-shrink-0 text-status-success"
            aria-label="执行成功"
          />
        ) : missingResult ? (
          <MinusCircle
            className="h-4 w-4 flex-shrink-0 text-text-tertiary"
            aria-hidden
          />
        ) : (
          <span className="h-1.5 w-1.5 flex-shrink-0 rounded-full bg-text-tertiary" />
        )}

        {/* 工具信息 */}
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-1">
          <code className="font-mono text-sm text-text">{tool}</code>

          {/* 耗时 */}
          {suspended && <span className="text-xs text-status-warning">已挂起，未执行</span>}
          {!running && !suspended && result && (
            <span className="flex-shrink-0 text-xs tabular-nums text-text-tertiary">
              {shortDuration(result.durationMs)}
            </span>
          )}

          {/* 执行中提示 */}
          {running && (
            <span className="flex-shrink-0 text-xs text-text-tertiary">执行中…</span>
          )}
          {missingResult && (
            <span className="flex-shrink-0 text-xs text-text-tertiary">未收到结果</span>
          )}

          {/* 结果预览（折叠时显示）*/}
          {!open && result && (
            <span
              className={cn(
                'min-w-0 flex-1 truncate font-mono text-xs',
                failed ? 'text-status-error' : 'text-text-tertiary'
              )}
            >
              {resultPreview(result)}
            </span>
          )}
        </div>
      </button>

      {/* 展开内容：参数 + 结果 */}
      {open && (
        <div className="mt-2 flex max-w-full flex-col gap-2 animate-slide-down">
          {/* 参数 */}
          {hasArgs && (
            <div className="overflow-hidden rounded-lg border border-border bg-surface-2">
              <div className="border-b border-border px-3 py-1.5">
                <span className="text-xs font-medium text-text-secondary">参数{previewNote(prettyArgs)}</span>
              </div>
              <pre tabIndex={0} className="max-h-[320px] overflow-auto p-3 text-xs leading-relaxed">
                {prettyArgs}
              </pre>
            </div>
          )}

          {/* 结果 */}
          {result && (
            <div
              className={cn(
                'overflow-hidden rounded-lg border bg-surface-2',
                failed ? 'border-status-error' : 'border-border'
              )}
            >
              <div
                className={cn(
                  'border-b px-3 py-1.5',
                  failed ? 'border-status-error' : 'border-border'
                )}
              >
                <span
                  className={cn(
                    'text-xs font-medium',
                    failed ? 'text-status-error' : 'text-text-secondary'
                  )}
                >
                  {suspended ? '挂起说明' : failed ? '错误' : '输出'}
                  {previewNote(result.err || result.text)}
                </span>
              </div>
              <pre tabIndex={0}
                className={cn(
                  'max-h-[320px] overflow-auto p-3 text-xs leading-relaxed',
                  failed && 'text-status-error'
                )}
              >
                {pretty(result.err || result.text)}
              </pre>
            </div>
          )}
        </div>
      )}
    </div>
  )
}
