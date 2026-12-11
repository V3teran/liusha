import { Loader2 } from 'lucide-react'
import type { Message } from '@/api/types'
import { agentProfile } from '@/lib/agentColor'
import { ToolCallCard, type ToolResultInfo } from './cards/ToolCallCard'
import { FoldToggle } from './Fold'
import type { ToolPairs } from './threadRows'
import type { Expansion } from './useExpansion'

interface StepToolsProps {
  /** 这一步的工具过程事件（调用与结果） */
  tools: Message[]
  /** 这一步的折叠组在时间线里的标识（见 threadRows 的 groupSteps） */
  foldKey: string
  expansion: Expansion
  /** 执行中的调用：已发 tool_call 未见配对 tool_result（任务活跃时才有） */
  runningSeqs?: Set<number>
  pairs?: Pick<ToolPairs, 'matched' | 'matchedResultSeqs'>
  /** 任务已终态：悬挂 call（有 call 无 result）按「已中断」呈现而非脉冲点 */
  ended?: boolean
}

/**
 * 一步里的工具调用：折叠成一行组头（次数 + 工具名预览），展开后一次调用一张卡（调用与结果同卡，配不上调用的结果也是一张）。
 * 它排在这一步的思考之后——先想了什么，再为此做了什么（见 RoundSteps）。
 */
export function StepTools({ tools, foldKey, expansion, runningSeqs, pairs, ended }: StepToolsProps) {
  const accent = agentProfile(tools[0]?.metadata?.agent_name).accent
  const expanded = expansion.isFoldOpen(foldKey)

  const calls = tools.filter((t) => t.metadata?.kind === 'tool_call')
  const callCount = calls.length > 0 ? calls.length : tools.length
  // 孤儿结果只渲染本组的（每个 result 消息只落在一个折叠组）——用全局的孤儿列表时，
  // 任一组展开都会重复渲染全会话的孤儿。
  const orphans = pairs
    ? tools.filter(
        (t) => t.metadata?.kind === 'tool_result' && !pairs.matchedResultSeqs.has(t.seq),
      )
    : tools.filter((t) => t.metadata?.kind === 'tool_result')

  const running = !!runningSeqs && calls.some((t) => runningSeqs.has(t.seq))

  const counts: Record<string, number> = {}
  for (const t of tools) {
    if (t.metadata?.kind !== 'tool_call') continue
    const name = t.metadata?.tool_name
    if (name) counts[name] = (counts[name] ?? 0) + 1
  }
  const entries = Object.entries(counts).sort((a, b) => b[1] - a[1])
  const head = entries
    .slice(0, 4)
    .map(([n, c]) => (c > 1 ? `${n} ×${c}` : n))
    .join('、')
  const preview = entries.length > 4 ? `${head} 等` : head

  return (
    // 不带外边距：它与这一步的思考、与下一步之间的间隔由 RoundSteps 给
    <div>
      <FoldToggle open={expanded} onToggle={() => expansion.toggleFold(foldKey)}>
        {running && <Loader2 className="h-3 w-3 flex-none motion-safe:animate-spin text-accent" aria-hidden />}
        {/* 次数与状态是组头的要义，不收缩、不折行；空间不够时只让工具名预览截断——
            中文任意两字之间都能断行，可收缩的中文片段会先被压成逐字竖排 */}
        <span className="flex-none whitespace-nowrap font-semibold">{callCount} 次工具调用</span>
        {running && <span className="flex-none whitespace-nowrap text-text-tertiary">执行中…</span>}
        {!expanded && preview && (
          <span className="min-w-0 max-w-[320px] truncate font-mono text-text-tertiary">· {preview}</span>
        )}
      </FoldToggle>
      {expanded && (
        <div className="mt-1.5 flex flex-col gap-1.5 animate-slide-down">
          {calls.map((t) => {
            const paired = pairs?.matched.get(t.seq)
            const result: ToolResultInfo | undefined = paired
              ? {
                  text: paired.metadata?.result || '',
                  durationMs: paired.metadata?.duration_ms || 0,
                  err: paired.metadata?.err || '',
                }
              : undefined
            return (
              <ToolCallCard
                key={t.seq}
                tool={t.metadata?.tool_name || ''}
                args={t.metadata?.args || ''}
                accent={accent}
                running={runningSeqs?.has(t.seq)}
                ended={ended}
                result={result}
                open={expansion.isCallOpen(t.seq)}
                onToggle={() => expansion.toggleCall(t.seq)}
              />
            )
          })}
          {orphans.map((t) => (
            <ToolCallCard
              key={t.seq}
              tool={t.metadata?.tool_name || ''}
              args=""
              accent={accent}
              result={{
                text: t.metadata?.result || '',
                durationMs: t.metadata?.duration_ms || 0,
                err: t.metadata?.err || '',
              }}
              open={expansion.isCallOpen(t.seq)}
              onToggle={() => expansion.toggleCall(t.seq)}
            />
          ))}
        </div>
      )}
    </div>
  )
}
