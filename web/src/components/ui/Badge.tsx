import type { ReactNode } from 'react'
import { cn } from '@/lib/utils'

/**
 * Badge - 编号的描边药丸（C1、H1 这类不随状态变化的永久标识）。
 * 状态、严重度、来源在全站都是「色点 + 同色文字」，不带框；带框的药丸只留给编号，两种形态不会混。
 */
export function Badge({ className, children }: { className?: string; children: ReactNode }) {
  return (
    <span
      className={cn(
        'inline-flex w-fit items-center whitespace-nowrap rounded-full border border-current px-2 py-0.5 font-mono text-xs leading-none',
        className,
      )}
    >
      {children}
    </span>
  )
}
