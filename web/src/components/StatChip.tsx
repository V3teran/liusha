import { cn } from '@/lib/utils'

interface StatChipProps {
  label: string
  value: string
  title?: string
}

/**
 * StatChip - 统计芯片组件
 *
 * 指标条惯例（可观测面板的通用读法）：
 * 1. 标签小灰字，数值主色字（视觉层次）
 * 2. 紧凑布局，带悬停提示的芯片在悬停时换一档底色（看得出有提示）
 * 颜色只留给数据本身：芯片不带彩色边条，并排的几个指标靠标签区分，不靠颜色。
 */
export function StatChip({ label, value, title }: StatChipProps) {
  return (
    <span
      className={cn(
        'inline-flex h-7 items-center gap-1.5 rounded-md border border-border bg-surface px-2.5 text-xs',
        title != null && 'transition-colors hover:border-border-strong hover:bg-surface-2',
      )}
      title={title}
    >
      <span className="text-text-secondary">{label}</span>
      <span className="text-sm font-medium tabular-nums text-text">{value}</span>
    </span>
  )
}
