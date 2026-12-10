import { Settings2 } from 'lucide-react'
import type { ToolCallView } from './toolCalls'

interface RequestedToolCallProps {
  call: ToolCallView
}

// 模型在一条消息里请求调用的一个工具：工具名标题 + 美化参数（只是请求，结果不在这里）。
// 取代裸 JSON.stringify——审计/调试时一眼看清「调了哪个工具、传了什么参数」。
export function RequestedToolCall({ call }: RequestedToolCallProps) {
  return (
    <div className="mb-2 overflow-hidden rounded-lg border border-border last:mb-0">
      <div className="flex items-center gap-1.5 border-b border-border bg-accent/[0.09] px-2.5 py-1.5">
        <Settings2 className="h-3 w-3 flex-shrink-0 text-accent/70" aria-hidden="true" />
        <span className="font-mono text-sm font-semibold text-accent">{call.name}</span>
      </div>
      {call.args ? (
        <pre tabIndex={0} className="max-h-60 overflow-auto whitespace-pre-wrap break-words bg-surface-2 px-2.5 py-2 font-mono text-xs leading-relaxed text-text">
          {call.args}
        </pre>
      ) : (
        <span className="block px-2.5 py-1.5 text-xs text-text-tertiary">无参数</span>
      )}
    </div>
  )
}
