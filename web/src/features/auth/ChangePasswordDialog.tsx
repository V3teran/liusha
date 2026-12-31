import { useEffect, useState } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { Check } from 'lucide-react'
import { loginPath } from '@/lib/loginRedirect'
import * as Dialog from '@radix-ui/react-dialog'
import { changePassword } from '@/api/auth'
import { useAuthStore } from '@/stores/auth'
import { byteLength, cn } from '@/lib/utils'
import { Button } from '@/components/ui/Button'
import { FIELD_LABEL_CLASS, INPUT_CLASS } from '@/components/ui/control'
import { DialogClose } from '@/components/ui/DialogClose'
import { focusFirstField } from '@/components/ui/focusFirstField'
import { InlineError } from '@/components/ui/InlineError'
import { RevealToggle } from '@/components/ui/RevealToggle'
import { useReturnFocus } from '@/hooks/useReturnFocus'
import { errorText } from '@/api/client'

/**
 * 修改密码弹层。
 *
 * 成功后服务端吊销该账号全部会话（含当前）——这里展示确认文案后引导回登录页，
 * 用新密码重新认证。这是有意的强失效语义：凭证变更后旧会话一律不再可信。
 */



interface ChangePasswordDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
}

export function ChangePasswordDialog({ open, onOpenChange }: ChangePasswordDialogProps) {
  const navigate = useNavigate()
  const location = useLocation()
  const clear = useAuthStore((s) => s.clear)

  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [confirm, setConfirm] = useState('')
  const [reveal, setReveal] = useState(false)
  const [error, setError] = useState('')
  const [invalid, setInvalid] = useState('')
  const [success, setSuccess] = useState(false)
  const [busy, setBusy] = useState(false)

  // 每次打开重置表单（含成功态）。
  useEffect(() => {
    if (open) {
      setCurrent('')
      setNext('')
      setConfirm('')
      setReveal(false)
      setInvalid('')
      setError('')
      setSuccess(false)
      setBusy(false)
    }
  }, [open])

  function submit(e: React.FormEvent) {
    e.preventDefault()
    if (busy || success) return
    const report = (field: 'current' | 'next' | 'confirm', message: string) => {
      setInvalid(field)
      setError(message)
      e.currentTarget.querySelector<HTMLInputElement>(`#pwd-${field}`)?.focus()
    }
    if (!current || !next || !confirm) {
      return report(!current ? 'current' : !next ? 'next' : 'confirm', '请填写全部字段')
    }
    if (byteLength(next) < 8) return report('next', '新密码至少 8 字节')
    if (byteLength(next) > 72) return report('next', '新密码至多 72 字节')
    if (next === current) return report('next', '新密码不能与当前密码相同')
    if (next !== confirm) return report('confirm', '两次输入的新密码不一致')
    setError('')
    setInvalid('')
    setBusy(true)
    changePassword(current, next)
      .then(() => {
        setSuccess(true)
        // 全部会话已被服务端吊销：短暂展示结果后回登录页重新认证，认证后回到当前页面。
        window.setTimeout(() => {
          clear()
          navigate(loginPath(location.pathname + location.search), { replace: true })
        }, 1500)
      })
      .catch((err: Error) => setError(errorText(err, '修改密码失败')))
      .finally(() => setBusy(false))
  }

  const returnFocus = useReturnFocus(open)
  return (
    <Dialog.Root open={open} onOpenChange={onOpenChange}>
      <Dialog.Portal>
        <Dialog.Overlay className="app-overlay" />
        <Dialog.Content aria-describedby={undefined} className="tac-modal centered-dialog w-[440px] rounded-xl border border-border bg-surface shadow-lg outline-none" onOpenAutoFocus={focusFirstField} onCloseAutoFocus={returnFocus}>
          <div className="flex items-center justify-between border-b border-border px-5 py-3">
            <Dialog.Title className="text-base font-semibold text-text">修改密码</Dialog.Title>
            <DialogClose />
          </div>

          <form className="flex flex-col" noValidate onSubmit={submit} onChange={() => { setInvalid(''); setError('') }}>
            <div className="flex flex-col gap-4 px-5 py-4">
              {(
                [
                  ['current', '当前密码', current, setCurrent, 'current-password'],
                  ['next', '新密码', next, setNext, 'new-password'],
                  ['confirm', '确认新密码', confirm, setConfirm, 'new-password'],
                ] as const
              ).map(([id, label, value, setValue, autoComplete]) => (
                <div key={id}>
                  <label htmlFor={`pwd-${id}`} className={cn(FIELD_LABEL_CLASS, 'mb-1.5 block')}>
                    {label}
                  </label>
                  <div className="relative">
                    <input
                      id={`pwd-${id}`}
                      type={reveal ? 'text' : 'password'}
                      className={cn(INPUT_CLASS, 'pr-9')}
                      autoComplete={autoComplete}
                      value={value}
                      onChange={(e) => setValue(e.target.value)}
                      required
                      aria-invalid={invalid === id || undefined}
                      aria-describedby={invalid === id ? 'password-error' : undefined}
                      placeholder={id === 'next' ? '8–72 字节' : undefined}
                    />
                    {id === 'next' && <RevealToggle revealed={reveal} onToggle={() => setReveal((v) => !v)} noun="密码" />}
                  </div>
                </div>
              ))}

              {error && (
                <InlineError id="password-error">{error}</InlineError>
              )}
              {success && (
                <div className="flex items-center gap-1.5 text-xs text-status-success">
                  <Check aria-hidden className="h-3.5 w-3.5 flex-shrink-0" />
                  密码已修改，全部会话已下线，正在前往登录页…
                </div>
              )}
            </div>

            <div className="flex items-center justify-end gap-2 rounded-b-xl border-t border-border bg-surface-2 px-5 py-3">
              <Dialog.Close asChild>
                <Button variant="secondary">取消</Button>
              </Dialog.Close>
              <Button type="submit" disabled={busy || success}>
                {busy ? '提交中…' : '确认修改'}
              </Button>
            </div>
          </form>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  )
}
