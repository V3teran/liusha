import { useLayoutEffect, useRef, type ReactNode } from 'react'
import { ChevronRight, Loader2, type LucideIcon } from 'lucide-react'
import { cn } from '@/lib/utils'
import type { Expansion } from './useExpansion'

/**
 * 卡里的过程细节（内部思考、结构化输出、一步的工具调用）都折叠成同一种组头：一行小胶囊，点开在下方
 * 展开。展开状态由时间线持有（见 useExpansion）：一轮出了终稿会换位置重挂，正在读的展开内容不能
 * 因此折回去。组件不带外边距，间隔由排它的容器给。
 */

const headClass =
  'inline-flex max-w-full items-center gap-1.5 rounded-md border border-border bg-surface-2 px-2.5 py-1 text-xs text-text-secondary'

/** 展开后的内容框：超长时框内滚动，可用键盘聚焦滚动（WCAG 2.1.1）。 */
const bodyClass =
  'mt-1.5 max-h-56 overflow-y-auto rounded-lg border border-border/60 bg-background/40 px-3 py-2.5 text-xs leading-relaxed text-text-secondary whitespace-pre-wrap'

/** 折叠组头：展开指示 + 调用方给的内容（图标、标题、计数、预览）。 */
export function FoldToggle({ open, onToggle, children }: { open: boolean; onToggle: () => void; children: ReactNode }) {
  return (
    <button
      type="button"
      onClick={onToggle}
      aria-expanded={open}
      className={cn(headClass, 'hover:bg-surface hover:text-text')}
    >
      <ChevronRight className={cn('h-3 w-3 flex-none transition-transform', open && 'rotate-90')} aria-hidden />
      {children}
    </button>
  )
}

/** 一段折叠的过程文字：收起是一行组头，展开是组头下方的内容框。 */
export function Fold({
  icon: Icon,
  label,
  text,
  foldKey,
  expansion,
}: {
  icon: LucideIcon
  label: string
  text: string
  /** 这处折叠在时间线里的标识（展开状态按它记） */
  foldKey: string
  expansion: Expansion
}) {
  const open = expansion.isFoldOpen(foldKey)
  return (
    <div>
      <FoldToggle open={open} onToggle={() => expansion.toggleFold(foldKey)}>
        <Icon className="h-3 w-3 flex-none" aria-hidden />
        <span className="font-semibold">{label}</span>
      </FoldToggle>
      {open && (
        <div tabIndex={0} role="region" aria-label={label} className={cn(bodyClass, 'animate-slide-down')}>
          {text}
        </div>
      )}
    </div>
  )
}

/**
 * 还在流式写的一段过程文字：同一个组头与内容框，只是开着、不能收起，组头写明还在写。写完落定后
 * 它换成收起的 Fold——同一件东西前后一个样子。内容框跟着新写出的字滚到底；人往上翻着看时不跟。
 */
export function OpenFold({
  icon: Icon,
  label,
  status,
  text,
}: {
  icon: LucideIcon
  label: string
  /** 组头上写明它在做什么，如「思考中…」 */
  status: string
  text: string
}) {
  const bodyRef = useRef<HTMLDivElement>(null)
  const followRef = useRef(true)
  useLayoutEffect(() => {
    const el = bodyRef.current
    if (el && followRef.current) el.scrollTop = el.scrollHeight
  }, [text])
  const onScroll = () => {
    const el = bodyRef.current
    if (el) followRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24
  }
  return (
    <div>
      <div className={headClass}>
        <Loader2 className="h-3 w-3 flex-none animate-spin text-accent" aria-hidden />
        <Icon className="h-3 w-3 flex-none" aria-hidden />
        <span className="font-semibold">{label}</span>
        <span className="text-text-tertiary">{status}</span>
      </div>
      <div ref={bodyRef} onScroll={onScroll} tabIndex={0} role="region" aria-label={label} className={bodyClass}>
        {text}
      </div>
    </div>
  )
}
