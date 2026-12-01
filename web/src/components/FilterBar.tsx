import { createContext, type ReactNode } from 'react'
import { X } from 'lucide-react'
import { cn } from '@/lib/utils'

/** 控件是否位于筛选栏内：筛选栏有统一的「清空筛选」，栏内的搜索框不再自带清空钮。 */
export const InFilterBar = createContext(false)

interface FilterBarProps {
  /** 筛选控件（全站顺序：枚举下拉 粗→细 → 关键词搜索 → 时间范围 → 布尔开关） */
  children: ReactNode
  /** 右侧附属区：分页器 / 计数等，始终钉在首行右端，不随筛选控件换行 */
  trailing?: ReactNode
  /** 是否存在生效中的筛选（含搜索词），决定「清空筛选」是否出现 */
  canReset: boolean
  /** 清空栏内全部筛选条件（含搜索词） */
  onReset: () => void
  /** 地标名（读屏「搜索」区域），缺省「筛选」 */
  label?: string
  className?: string
}

/**
 * 列表页筛选栏（全站唯一形态）：位于页头与内容滚动区之间、不随内容滚动。有筛选条件生效时
 * 出现「清空筛选」——每个筛选栏都必须接上清空（canReset / onReset 必填），全站同一种退出方式。
 *
 * 布局：左侧筛选控件组可换行；右侧附属区固定在首行右端。栏本身窄于 36rem 时上下堆叠，筛选控件
 * 改排成两列网格、各自撑满一格（桌面上的定宽在窄处换行后左右参差），搜索框通栏。
 *
 * 断点按栏自己的宽度（容器查询）而不是视口：筛选栏会放进主从布局的列表栏，视口很宽、列表栏很窄
 * 时按视口判断会走横排——1024 宽度打开任务详情后列表栏只剩约 300px，下拉框被挤成只剩箭头、
 * 「共 16 条」只剩一个「条」字。栏内控件的宽度也只按这个容器切换，不写 sm: 一类视口断点。
 */
export function FilterBar({ children, trailing, canReset, onReset, label = '筛选', className }: FilterBarProps) {
  return (
    <div
      role="search"
      aria-label={label}
      className={cn('@container flex-shrink-0 border-b border-border-subtle bg-surface/50 px-6 py-2.5', className)}
    >
      <div className="flex flex-col gap-3 @xl:flex-row @xl:items-start">
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2.5 @max-xl:grid @max-xl:grid-cols-2 @max-xl:[&>*]:w-full">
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
        </div>
        {trailing && <div className="flex h-9 flex-shrink-0 items-center gap-3">{trailing}</div>}
      </div>
    </div>
  )
}
