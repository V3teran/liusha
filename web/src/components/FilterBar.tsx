import { createContext, type ReactNode, useEffect, useRef, useState } from 'react'
import { X } from 'lucide-react'
import { cn } from '@/lib/utils'

/** 控件是否位于筛选栏内：筛选栏有统一的「清空筛选」，栏内的搜索框不再自带清空钮。 */
export const InFilterBar = createContext(false)

interface FilterBarProps {
  /** 筛选控件（全站顺序：枚举下拉 粗→细 → 关键词搜索 → 时间范围 → 布尔开关） */
  children: ReactNode
  /** 右侧附属区：分页器 / 计数等，靠右；与筛选控件放不进同一行时整块换到最后一行 */
  trailing?: ReactNode
  /** 是否有可清空的筛选（含未提交的搜索草稿） */
  canReset: boolean
  /** 清空栏内全部筛选条件（含搜索词） */
  onReset: () => void
  /** 地标名（读屏「搜索」区域），缺省「筛选」 */
  label?: string
  className?: string
}

/**
 * 列表页筛选栏（全站唯一形态）：位于页头与内容滚动区之间、不随内容滚动。有筛选条件或搜索草稿时
 * 出现「清空筛选」——每个筛选栏都必须接上清空（canReset / onReset 必填），全站同一种退出方式。
 *
 * 布局：筛选控件与右侧附属区（分页器 / 计数）在同一个可换行的容器里，附属区靠右。全都放得下时
 * 是一行；放不下时附属区整块换到下一行右端，筛选控件照常使用整行宽度。附属区不钉在首行：
 * 钉在首行等于每一行都先扣掉它的宽度再排筛选控件，1024 宽的操作页筛选区只剩约 390px，
 * 三个控件排成三行而右侧空着——同一个栏，换行后是「筛选一行 + 分页一行」。
 *
 * 横屏手机需同时容下导航、页头、统计和表格；筛选栏可独立滚动，至少露出一排控件。
 * 栏本身窄于 36rem 时上下堆叠，筛选控件改排成两列网格、各自撑满一格（桌面上的定宽在窄处
 * 换行后左右参差），搜索框通栏，附属区独占一行靠右。
 *
 * 断点按栏自己的宽度（容器查询）而不是视口：筛选栏会放进主从布局的列表栏，视口很宽、列表栏很窄
 * 时按视口判断会走横排——1024 宽度打开任务详情后列表栏只剩约 300px，下拉框被挤成只剩箭头、
 * 「共 16 条」只剩一个「条」字。栏内控件的宽度也只按这个容器切换，不写 sm: 一类视口断点。
 */
export function FilterBar({ children, trailing, canReset, onReset, label = '筛选', className }: FilterBarProps) {
  const barRef = useRef<HTMLDivElement>(null)
  const controlsRef = useRef<HTMLDivElement>(null)
  const [scrollable, setScrollable] = useState(false)
  useEffect(() => {
    const bar = barRef.current!
    // 达到高度上限后，控件换行只改变内层高度；没有溢出时不多占一次 Tab。
    const observer = new ResizeObserver(() => {
      setScrollable(bar.scrollHeight > bar.clientHeight || bar.scrollWidth > bar.clientWidth)
    })
    observer.observe(bar)
    observer.observe(controlsRef.current!)
    return () => observer.disconnect()
  }, [])

  return (
    <div
      ref={barRef}
      role="search"
      aria-label={label}
      tabIndex={scrollable ? 0 : undefined}
      className={cn('@container max-h-[clamp(3.5rem,100dvh-15rem,40dvh)] flex-shrink-0 overflow-y-auto border-b border-border-subtle bg-surface px-3 py-2 sm:px-6', className)}
    >
      <div ref={controlsRef} className="flex flex-wrap items-center gap-2 @max-xl:grid @max-xl:grid-cols-2 @max-xl:[&>*]:w-full">
        <InFilterBar.Provider value={true}>{children}</InFilterBar.Provider>
        {canReset && (
          <button
            type="button"
            onClick={onReset}
            className="inline-flex h-9 items-center gap-1 rounded-lg px-2.5 text-sm text-text-secondary transition-colors hover:bg-surface-2 hover:text-text"
          >
            <X aria-hidden className="h-3.5 w-3.5" />
            清空筛选
          </button>
        )}
        {trailing && (
          <div className="ml-auto flex h-9 items-center gap-3 @max-xl:col-span-2 @max-xl:ml-0 @max-xl:justify-end">{trailing}</div>
        )}
      </div>
    </div>
  )
}
