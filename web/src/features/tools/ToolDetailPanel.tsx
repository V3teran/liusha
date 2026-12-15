import type { ToolAvailability, ToolDetail } from '@/api/types'
import { UNAVAILABLE_HINT, categoryLabel, unavailable } from './toolMeta'
import { KindLabel } from './KindLabel'
import { SearchServices } from './SearchServices'
import { AgentAssignSection } from '@/components/AgentAssignSection'
import { FIELD_LABEL_CLASS, SECTION_TITLE_CLASS } from '@/components/ui/control'
import { cn } from '@/lib/utils'
import { EmptyState } from '@/components/ui/EmptyState'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'

// 工具详情面板（主从视图右栏常驻，非 modal）。四态：未选 / 加载中 / 加载失败 / 已选。
// 已选态展示：种类标注 + 分类 + 可用性 + 完整描述 +（web_search）搜索服务 + 全量智能体（已装配者
// 高亮，点击装/卸）。
// 装配态 involved 由后端权威计算并随 detail 下发，本组件只渲染与回调，不自算成员关系。
export function ToolDetailPanel({
  detail,
  loading,
  error,
  onRetry,
  savingCode,
  onToggle,
}: {
  detail: ToolDetail | null
  loading: boolean
  error: string
  onRetry: () => void
  savingCode: string | null
  onToggle: (code: string, next: boolean) => void
}) {
  const tool = detail?.tool
  const allowedCount = detail?.agents.filter((a) => a.involved).length ?? 0
  const missing = tool ? unavailable(tool) : null

  if (loading && !detail) {
    return (
      <PanelFrame>
        {/* 与下面两种状态同一位置：铺满面板后居中 */}
        <LoadingState className="h-full" />
      </PanelFrame>
    )
  }

  if (error && !detail) {
    return (
      <PanelFrame>
        <ErrorState message={error} onRetry={onRetry} className="h-full" />
      </PanelFrame>
    )
  }

  if (!tool) {
    return (
      <PanelFrame>
        <EmptyState kind="unselected" noun="工具" hint="选择一个工具，查看完整描述并装配到智能体。" className="h-full" />
      </PanelFrame>
    )
  }

  return (
    <PanelFrame>
      <div className="flex items-center gap-2 border-b border-border px-5 py-4">
        <h2 className="truncate font-mono text-base font-semibold text-text">{tool.name}</h2>
        <KindLabel kind={tool.kind} />
      </div>
      <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto px-5 py-4">
        <dl className="grid grid-cols-[auto_1fr] items-baseline gap-x-3 gap-y-2 text-sm">
          <dt className={FIELD_LABEL_CLASS}>分类</dt>
          <dd className="text-text">{categoryLabel(tool)}</dd>
          <dt className={FIELD_LABEL_CLASS}>状态</dt>
          <dd className={missing ? 'text-status-warning' : 'text-text'}>{availabilityLabel(tool.availability)}</dd>
        </dl>
        {missing && allowedCount > 0 && (
          <p role="note" className="rounded-md border border-status-warning/40 px-3 py-2 text-xs text-status-warning">
            {UNAVAILABLE_HINT[missing]}：装配它的 {allowedCount} 个智能体运行时无法调用
          </p>
        )}
        <section>
          <h3 className={cn(SECTION_TITLE_CLASS, 'mb-2')}>描述</h3>
          <p className="whitespace-pre-wrap break-words text-sm leading-relaxed text-text">
            {tool.description || '暂无描述'}
          </p>
        </section>
        {tool.name === 'web_search' && <SearchServices target="web" />}
        {tool.name === 'code_search' && <SearchServices target="code" />}
        <AgentAssignSection
          agents={detail?.agents ?? []}
          savingCode={savingCode}
          onToggle={onToggle}
        />
      </div>
    </PanelFrame>
  )
}

function availabilityLabel(a: ToolAvailability | null): string {
  if (a === null) return '状态未知'
  if (a === 'available') return '可用'
  return UNAVAILABLE_HINT[a]
}

// 面板外框：与卡片同质感的圆角描边容器，撑满右栏高度。
function PanelFrame({ children }: { children: React.ReactNode }) {
  return (
    <div className="flex h-full min-h-0 flex-col overflow-hidden rounded-xl border border-border bg-surface">
      {children}
    </div>
  )
}

