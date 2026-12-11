import { Eye, EyeOff } from 'lucide-react'

/**
 * 密码 / 密钥输入框里的「显示 / 隐藏」切换：贴在输入框右缘、占满输入框高度（输入框需留 `pr-9` 并
 * `relative` 包一层）。点击区 36px 宽——图标只有 16px，WCAG 2.2 要求点击目标至少 24×24。
 */
export function RevealToggle({ revealed, onToggle, noun }: { revealed: boolean; onToggle: () => void; noun: string }) {
  return (
    <button
      type="button"
      onClick={onToggle}
      aria-label={`${revealed ? '隐藏' : '显示'}${noun}`}
      className="absolute inset-y-0 right-0 flex w-9 items-center justify-center rounded-r-lg text-text-tertiary transition-colors hover:text-text"
    >
      {revealed ? <EyeOff className="h-4 w-4" /> : <Eye className="h-4 w-4" />}
    </button>
  )
}
