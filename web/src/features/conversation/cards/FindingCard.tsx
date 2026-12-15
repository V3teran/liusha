import { severityColorOf, severityLabel, severityTextColor } from '@/lib/severity'

interface FindingCardProps {
  summary: string
  severity: string
  host?: string
  target?: string
}

// 坐实发现卡：评估者坐实的主张（晋升 result 节点）经 ClaimSink 落库即发
// finding 事件——领域词中性（信息收集成果与漏洞同为「发现」，severity 的
// info 档即非漏洞成果），分级配色沿用 severity 单一真相源。
//
// 严重度落在两处、同一个颜色：左侧色条（在一屏卡片里认出「这是一条发现」并一眼分级）与
// 分级文字（严重/高危/中危/低危/信息，与发现列表同一套中文和取色）；目标行显式标注「目标」，
// 不再把严重度中文标签错当 host 前缀。
export function FindingCard({ summary, severity, host, target }: FindingCardProps) {
  // 类型守卫：severity 应为非空字符串，否则兜底为 'info'
  const rawSev = typeof severity === 'string' && severity.trim() !== '' ? severity : 'info'
  const sev = rawSev.toLowerCase()

  // 类型守卫：确保 severityLabel[sev] 返回字符串
  const label = severityLabel[sev] || sev

  return (
    <div
      data-card="finding"
      className="rounded-xl border border-l-[3px] bg-surface px-4 py-3"
      style={{
        // 卡面是中性表面：整卡铺色会让一屏发现看起来全是警报
        borderColor: 'var(--border)',
        borderLeftColor: severityColorOf(sev),
      }}
    >
      <div className="flex items-start gap-2">
        <span className="flex-shrink-0 text-xs font-medium" style={{ color: severityTextColor(sev) }}>
          {label}
        </span>
        <div className="min-w-0 flex-1 text-sm font-medium leading-normal">{summary || '（无标题）'}</div>
      </div>
      {(host || target) && (
        <div className="mt-2 flex items-baseline gap-1.5 text-xs">
          <span className="flex-shrink-0 text-text-secondary">目标</span>
          <span className="wrap-anywhere font-mono text-text-secondary">{target || host}</span>
        </div>
      )}
    </div>
  )
}
