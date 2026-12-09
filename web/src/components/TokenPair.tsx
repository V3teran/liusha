import { shortTokens } from '@/lib/format'
import { cn } from '@/lib/utils'

/**
 * TokenPair：输入/输出 token 的统一呈现——↑输入 ↓输出、tabular-nums 右对齐、
 * 悬停精确值。token 是中性度量数据（不是告警/风险），不借用发现严重度色板
 * （曾用 sev-info/sev-high 把「输出」染成高危红，语义错位）；对话页、任务
 * 列表、模型调用三面共用，一处定终身。
 */
export function TokenPair({
  inTokens,
  outTokens,
  cachedTokens,
  className,
}: {
  inTokens: number
  outTokens: number
  cachedTokens?: number
  className?: string
}) {
  const title = [`输入 ${inTokens.toLocaleString()}`, `输出 ${outTokens.toLocaleString()}`]
  if (cachedTokens && cachedTokens > 0) title.push(`缓存命中 ${cachedTokens.toLocaleString()}`)
  return (
    <span
      className={cn('whitespace-nowrap text-xs tabular-nums text-text', className)}
      title={title.join(' · ')}
    >
      <span title="输入">↑{shortTokens(inTokens)}</span>{' '}
      <span title="输出">↓{shortTokens(outTokens)}</span>
    </span>
  )
}
