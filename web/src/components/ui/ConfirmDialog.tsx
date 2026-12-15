import * as Dialog from '@radix-ui/react-dialog'
import { AlertTriangle } from 'lucide-react'
import type { ReactNode } from 'react'
import { Button } from '@/components/ui/Button'
import { useReturnFocus } from '@/hooks/useReturnFocus'

interface ConfirmDialogProps {
  open: boolean
  /** Radix 受控开关：false = 取消（Esc / 点遮罩 / 点取消按钮都走这里）。 */
  onOpenChange: (open: boolean) => void
  title: string
  message: ReactNode
  /** 确认按钮文案，动词要具体（「确认停止」而非「确定」），与触发动作同名。 */
  confirmLabel: string
  /** 危险操作（不可逆）：确认钮用 danger 变体 + 标题带警示图标。 */
  danger?: boolean
  onConfirm: () => void
  /** 关闭后焦点还给谁：缺省还给打开时的焦点元素（useReturnFocus）；发起点在打开前就已失焦时
   *  （如从菜单项发起，菜单随即卸载）由调用方给出。 */
  returnFocusTo?: HTMLElement | null
}

// 通用确认弹层：替代 window.confirm 的站内形态（原生 confirm 无法套 Token、
// 在部分嵌入环境行为不一致）。取摆在 Confirm 前——首个可聚焦元素落在取消侧，
// 危险操作的安全默认是「不动手」。Esc/遮罩点击由 Radix 统一映射为取消。
export function ConfirmDialog({ open, onOpenChange, title, message, confirmLabel, danger, onConfirm, returnFocusTo }: ConfirmDialogProps) {
  const returnFocus = useReturnFocus(open)
  return (
    <Dialog.Root open={open} onOpenChange={onOpenChange}>
      <Dialog.Portal>
        <Dialog.Overlay className="app-overlay" />
        <Dialog.Content
          role="alertdialog"
          aria-modal
          className="tac-modal fixed inset-0 m-auto h-fit w-[360px] max-w-[calc(100vw-32px)] overflow-hidden rounded-xl border border-border bg-surface shadow-lg outline-none"
          onCloseAutoFocus={(e) => {
            if (!returnFocusTo?.isConnected) return returnFocus(e)
            e.preventDefault()
            returnFocusTo.focus()
          }}
        >
          <div className="px-5 py-4">
            <Dialog.Title className="flex items-center gap-2 text-base font-semibold text-text">
              {danger && <AlertTriangle className="h-4 w-4 text-status-error" aria-hidden />}
              {title}
            </Dialog.Title>
            <Dialog.Description className="mt-2 text-xs leading-relaxed text-text-secondary">
              {message}
            </Dialog.Description>
          </div>
          <div className="flex justify-end gap-2 border-t border-border bg-surface-2 px-5 py-3">
            <Button variant="secondary" size="sm" onClick={() => onOpenChange(false)}>
              取消
            </Button>
            <Button
              variant={danger ? 'danger' : 'primary'}
              size="sm"
              onClick={() => {
                onConfirm()
                onOpenChange(false)
              }}
            >
              {confirmLabel}
            </Button>
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  )
}
