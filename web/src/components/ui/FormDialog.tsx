import * as Dialog from '@radix-ui/react-dialog'
import { AlertTriangle } from 'lucide-react'
import type { FormEvent, ReactNode } from 'react'
import { Button } from '@/components/ui/Button'
import { confirmDiscard } from './confirm'
import { DialogClose } from './DialogClose'
import { focusFirstField } from './focusFirstField'
import { InlineError } from './InlineError'
import { useReturnFocus } from '@/hooks/useReturnFocus'

interface FormDialogProps {
  open: boolean
  /** Radix 受控开关：false = 取消（Esc / 点遮罩 / 点取消或关闭按钮）。提交中不可关闭。 */
  onOpenChange: (open: boolean) => void
  title: string
  /** 标题下的说明：提交会产生什么后果。 */
  description?: ReactNode
  /** 提交按钮文案，动词要具体（「确认否决」而非「确定」）。 */
  submitLabel: string
  /** 危险操作（不可逆）：提交钮用 danger 变体、标题带警示图标。 */
  danger?: boolean
  /** 表单内容是否可提交（必填项齐全）。 */
  canSubmit: boolean
  /** 提交进行中：提交钮禁用并显示进行态，防重复提交。 */
  pending: boolean
  /** 提交失败的原因（后端中文原因，见 errorText）。 */
  error?: string
  /** 填过内容：取消（Esc / 点遮罩 / 取消与关闭按钮）先确认丢弃，免得一下按掉写了半天的东西。 */
  dirty?: boolean
  onSubmit: () => void
  children: ReactNode
}

// 表单弹层：标题 + 说明 + 字段 + 提交 / 取消。与 ConfirmDialog 同一层级规格（app-overlay +
// tac-modal），区别在于它承载输入；⌘/Ctrl+Enter 在任一字段内即提交（多行输入框里 Enter
// 是换行）。打开时焦点落在第一个字段上（focusFirstField），不在标题栏的关闭按钮上；取消摆在提交前。
export function FormDialog({
  open,
  onOpenChange,
  title,
  description,
  submitLabel,
  danger,
  canSubmit,
  pending,
  error,
  dirty,
  onSubmit,
  children,
}: FormDialogProps) {
  const submit = (e?: FormEvent) => {
    e?.preventDefault()
    if (canSubmit && !pending) onSubmit()
  }
  const returnFocus = useReturnFocus(open)
  const cancel = async () => {
    if (pending) return
    if (dirty && !(await confirmDiscard())) return
    onOpenChange(false)
  }
  return (
    <Dialog.Root open={open} onOpenChange={(next) => (next ? onOpenChange(true) : void cancel())}>
      <Dialog.Portal>
        <Dialog.Overlay className="app-overlay" />
        <Dialog.Content className="tac-modal fixed inset-0 m-auto h-fit w-[520px] max-w-[calc(100vw-32px)] rounded-xl border border-border bg-surface shadow-lg outline-none" onOpenAutoFocus={focusFirstField} onCloseAutoFocus={returnFocus}>
          <form
            onSubmit={submit}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) submit(e)
            }}
          >
            <div className="flex items-center justify-between border-b border-border px-5 py-3.5">
              <Dialog.Title className="flex items-center gap-2 text-base font-semibold text-text">
                {danger && <AlertTriangle className="h-4 w-4 text-status-error" aria-hidden />}
                {title}
              </Dialog.Title>
              <DialogClose disabled={pending} />
            </div>
            <div className="flex flex-col gap-4 px-5 py-4">
              {description ? (
                <Dialog.Description className="text-xs leading-relaxed text-text-secondary">
                  {description}
                </Dialog.Description>
              ) : (
                <Dialog.Description className="sr-only">{title}</Dialog.Description>
              )}
              {children}
              {error && (
                <InlineError>{error}</InlineError>
              )}
            </div>
            <div className="flex items-center justify-end gap-2.5 border-t border-border bg-surface-2/50 px-5 py-3.5">
              <Button type="button" variant="secondary" disabled={pending} onClick={() => void cancel()}>
                取消
              </Button>
              <Button
                type="submit"
                variant={danger ? 'danger' : 'primary'}
                aria-keyshortcuts="Meta+Enter Control+Enter"
                disabled={!canSubmit || pending}
              >
                {pending ? '提交中…' : submitLabel}
              </Button>
            </div>
          </form>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  )
}
