import { ChevronRight, Trash2 } from 'lucide-react'
import type { ProviderConfig } from '@/api/types'
import { cn } from '@/lib/utils'
import { TYPE_LABEL } from './providerForm'

// 行头：显示名称 + 协议 + 默认模型 + 状态；展开态 chevron 转下（下拉展开的隐喻）。
export function RowHeader({
  p,
  expanded,
  disabled,
  onToggle,
  className,
}: {
  p: ProviderConfig
  expanded: boolean
  disabled?: boolean
  onToggle: () => void
  className?: string
}) {
  return (
    <button
      type="button"
      onClick={onToggle}
      disabled={disabled}
      aria-expanded={expanded}
      className={cn(
        'flex min-w-0 items-center gap-3 px-4 py-3 text-left transition-colors hover:bg-surface-2',
        expanded && 'bg-surface-2',
        className,
      )}
    >
      <span className="flex min-w-0 items-center gap-1.5">
        {!p.key_present && (
          <span
            role="img"
            aria-label="密钥未注入"
            title="密钥未注入，调用会失败"
            className="h-1.5 w-1.5 flex-shrink-0 rounded-full bg-status-warning"
          />
        )}
        <span className="min-w-0 truncate text-sm font-medium text-text">
          {p.display_name}
        </span>
      </span>
      {/* 窄屏只留名称与默认模型：协议与服务地址在展开的编辑区里都有，留着会把名称挤到只剩一个字母 */}
      <span className="flex-shrink-0 text-xs text-text-tertiary max-sm:hidden">{p.type && TYPE_LABEL[p.type]}</span>
      {/* 默认模型至多占行宽的三分之一：模型名常有三十多个字符，定宽会把它截成半截而右边还空着；
          行里放不下时先让给服务地址（地址是 flex-1，拿剩下的一切，最窄时让到看不见） */}
      <span className="min-w-0 max-w-[35%] truncate font-mono text-xs text-text-secondary">
        {p.default_model}
      </span>
      <span className="min-w-0 flex-1 truncate font-mono text-xs text-text-tertiary max-sm:hidden">{p.base_url}</span>
      {/* 收起的行里没有开关，「已停用」是唯一的说明 */}
      {!p.enabled && <span className="flex-shrink-0 text-xs text-text-secondary">已停用</span>}
      <ChevronRight
        className={cn(
          'h-3.5 w-3.5 flex-shrink-0 text-text-tertiary transition-transform',
          expanded && 'rotate-90',
        )}
      />
    </button>
  )
}

// 行级删除钮：垃圾桶 hover 淡显，首击变红「确认删除？」，再击才删；3 秒回退防误触。
export function RowDeleteButton({
  code,
  confirming,
  disabled,
  onArm,
  onConfirm,
}: {
  code: string
  confirming: boolean
  disabled: boolean
  onArm: () => void
  onConfirm: () => void
}) {
  return (
    <button
      type="button"
      onClick={confirming ? onConfirm : onArm}
      disabled={disabled}
      aria-label={confirming ? `确认删除 ${code}` : `删除 provider ${code}`}
      title={confirming ? '再点一次确认删除' : `删除 ${code}`}
      className={cn(
        'flex flex-shrink-0 items-center justify-center border-l border-border px-3 text-text-tertiary transition-colors hover:bg-status-error/10 hover:text-status-error',
        confirming ? 'bg-status-error/10 text-status-error' : 'hover-reveal',
        disabled && 'cursor-default opacity-40',
      )}
    >
      {confirming ? <span className="text-xs font-medium">确认删除？</span> : <Trash2 className="h-3.5 w-3.5" />}
    </button>
  )
}
