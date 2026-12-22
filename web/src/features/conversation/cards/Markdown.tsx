import { useMemo } from 'react'
import { renderMarkdown } from '@/lib/markdown'
import { handleCodeCopyClick } from '@/lib/markdownCopy'
import { cn } from '@/lib/utils'

interface MarkdownProps {
  content: string
  className?: string
  /** 正文里站内锚点链接（href 以 # 开头）的去处；不传则交给浏览器。 */
  onFollow?: (href: string) => void
}

// 共享的 markdown 富文本渲染：DOMPurify 消毒后的 HTML + 代码块复制事件委托。
// 供答复文字 / RoundConclusion 复用（两者渲染逻辑一致，仅外层容器样式不同）。
export function Markdown({ content, className, onFollow }: MarkdownProps) {
  // 解析与净化只跟着正文走：时间线每来一条消息整条都重渲染，长会话里几十张卡的正文都没变，
  // 每次重新解析一遍既慢又白做（实测 90 行的时间线一遍要两秒多）。
  const html = useMemo(() => renderMarkdown(content), [content])
  return (
    <div
      className={cn('markdown-body break-words text-sm leading-relaxed', className)}
      onClick={(e) => {
        const href = onFollow ? (e.target as HTMLElement).closest('a')?.getAttribute('href') : undefined
        if (onFollow && href?.startsWith('#')) {
          e.preventDefault()
          onFollow(href)
          return
        }
        handleCodeCopyClick(e)
      }}
      dangerouslySetInnerHTML={{ __html: html }}
    />
  )
}
