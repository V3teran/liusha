import { Download, User } from 'lucide-react'
import { attachmentDownloadUrl } from '@/api/attachments'
import type { AttachmentRef } from '@/api/types'
import { humanBytes, clockTime, fullTime } from '@/lib/format'
import { CopyButton } from '@/components/CopyButton'
import { TITLE_CLASS } from './CardHeader'

interface CommandBlockProps {
  content: string
  createdAt?: string
  /** 随消息提交的附件（metadata.attachments）：芯片点开即下载（工作区 raw 通道）。 */
  attachments?: AttachmentRef[]
  copied: boolean
  onCopy: () => void
}

export function CommandBlock({ content, createdAt, attachments, copied, onCopy }: CommandBlockProps) {
  return (
    <div data-card="command" className="flex justify-end pb-6">
      <div className="flex w-full max-w-3xl flex-col items-end">
        <div className="flex w-full gap-3">
          <div className="w-full rounded-2xl rounded-tr-md bg-accent-soft px-4 py-2.5">
            <div className={`text-accent ${TITLE_CLASS}`}>指令</div>
            {content && (
              <div className="mt-1 whitespace-pre-wrap break-words text-sm leading-relaxed text-text">{content}</div>
            )}
            {attachments && attachments.length > 0 && (
              <div className="mt-2 flex flex-wrap gap-1.5">
                {attachments.map((a) => (
                  <a
                    key={a.path}
                    href={attachmentDownloadUrl(a.path)}
                    download={a.name}
                    title={`下载 ${a.name}（${humanBytes(a.size)}）`}
                    className="inline-flex max-w-[240px] items-center gap-1.5 rounded-lg border border-accent/20 bg-background/60 px-2 py-1 text-xs text-accent transition-colors hover:border-accent hover:bg-accent/10"
                  >
                    <Download className="h-3 w-3 flex-shrink-0" />
                    <span className="truncate">{a.name}</span>
                    <span className="flex-shrink-0 tabular-nums opacity-75">{humanBytes(a.size)}</span>
                  </a>
                ))}
              </div>
            )}
          </div>
          {/* 头像与智能体卡同尺寸（28/16），装饰性：块内已有「指令」 */}
          <span aria-hidden className="flex h-7 w-7 flex-none items-center justify-center rounded-full bg-accent/10">
            <User className="h-4 w-4 text-accent" />
          </span>
        </div>
        <div className="mr-10 mt-1.5 flex items-center gap-2">
          {createdAt && (
            <time
              className="px-1 text-xs text-text-tertiary tabular-nums"
              dateTime={createdAt}
              title={fullTime(createdAt)}
            >
              {clockTime(createdAt)}
            </time>
          )}
          <CopyButton copied={copied} onClick={onCopy} size="sm" />
        </div>
      </div>
    </div>
  )
}
