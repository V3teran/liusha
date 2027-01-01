import type { ReactNode } from 'react'
import { usePageTitle } from '@/hooks/usePageTitle'

// 页面统一头部：固定 56px（h-14，与侧栏品牌行同高）+ 底部分隔线，把标题与下方内容分开。
// 只有标题，不设副标题：页面靠结构与控件本身说明用途，概念说明放在用到它的地方
// （字段、空态），不在页头常驻一行复述。右侧动作区经 children 注入。
export function PageHeader({ title, children }: { title: string; children?: ReactNode }) {
  usePageTitle(title)
  return (
    <header className="flex h-14 flex-shrink-0 items-center justify-between gap-2 border-b border-border bg-surface px-3 sm:gap-4 sm:px-6">
      <h1 className="min-w-0 truncate text-base font-semibold leading-tight text-text">{title}</h1>
      {children != null && <div className="flex flex-shrink-0 items-center gap-2 sm:gap-3">{children}</div>}
    </header>
  )
}
