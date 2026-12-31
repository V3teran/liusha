import { useEffect, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { safeNextPath } from '@/lib/loginRedirect'
import { usePageTitle } from '@/hooks/usePageTitle'
import * as authApi from '@/api/auth'
import { useAuthStore } from '@/stores/auth'
import { cn } from '@/lib/utils'
import { Button } from '@/components/ui/Button'
import { FIELD_LABEL_CLASS, INPUT_CLASS } from '@/components/ui/control'
import { InlineError } from '@/components/ui/InlineError'
import { RevealToggle } from '@/components/ui/RevealToggle'
import { errorText } from '@/api/client'

/**
 * 登录页（AppShell 之外的独立路由）。
 *
 * 会话是 HttpOnly Cookie，前端只拿到用户名。初始管理员由 api 首启时用
 * env 密码建立（无建号端点），这里只做登录。
 * 视觉遵循品牌体系：徽记与 favicon、侧栏统一用同一枚应用图标（黑白），
 * 输入框 / 按钮 / 错误内联反馈均用全站既有 token 与类名，不另造样式。
 */
export function LoginPage() {
  usePageTitle('登录')
  const navigate = useNavigate()
  // 登录后回到原来要去的页面（守卫 / 会话过期跳来时带的 ?next=，只接受站内路径）
  const [searchParams] = useSearchParams()
  const next = safeNextPath(searchParams.get('next'))
  const setAccount = useAuthStore((s) => s.setAccount)

  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [reveal, setReveal] = useState(false)
  const [error, setError] = useState('')
  const [checkRequired, setCheckRequired] = useState(false)
  const missingUser = checkRequired && !username
  const missingPassword = checkRequired && !password
  const missing = [missingUser && '用户名', missingPassword && '密码'].filter(Boolean).join('和')
  const [busy, setBusy] = useState(false)

  // 已登录直进主页（未登录的 me() 401 静默落在登录页）。
  useEffect(() => {
    let alive = true
    authApi
      .me()
      .then((me) => {
        if (!alive) return
        setAccount(me.username)
        navigate(next, { replace: true })
      })
      .catch(() => undefined)
    return () => {
      alive = false
    }
  }, [navigate, next, setAccount])

  function submit(e: React.FormEvent) {
    e.preventDefault()
    if (busy) return
    setError('')
    setCheckRequired(true)
    if (!username || !password) {
      e.currentTarget.querySelector<HTMLInputElement>(!username ? '#login-username' : '#login-password')?.focus()
      return
    }
    setBusy(true)
    authApi
      .login(username, password)
      .then((me) => {
        setAccount(me.username)
        navigate(next, { replace: true })
      })
      .catch((err: Error) => setError(errorText(err, '登录失败')))
      .finally(() => setBusy(false))
  }

  return (
    <main className="flex min-h-dvh items-center justify-center bg-background p-4">
      <div className="relative w-full max-w-[400px] rounded-xl border border-border bg-surface p-8 shadow-lg">
        {/* 品牌区：应用图标（黑白形态——黑剪影 + 近白渐变容器）+ 等宽品牌字。
            与侧栏徽记（BrandMark）、favicon 同一枚资产；资产自带 rx=28 圆角容器与
            发丝描边，深浅主题下都能与背景分离，外面不再加 ring/rounded，避免双边缘。 */}
        <div className="flex flex-col items-center gap-3">
          <img src="/brand/app-icon.svg" alt="liusha" className="h-12 w-12" />
          <div className="text-center">
            <h1 className="brand-mark block font-mono text-xl font-semibold leading-tight">liusha</h1>
            <span className="mt-0.5 block text-xs text-text-tertiary">LLM 智能化渗透测试平台</span>
          </div>
        </div>

        <form className="mt-6 flex flex-col gap-4" onSubmit={submit} noValidate onChange={() => setError('')}>
          <div>
            <label htmlFor="login-username" className={cn(FIELD_LABEL_CLASS, 'mb-1.5 block')}>
              用户名
            </label>
            <input
              id="login-username"
              name="username"
              required
              aria-invalid={missingUser || undefined}
              aria-describedby={missingUser ? 'login-error' : undefined}
              className={INPUT_CLASS}
              autoComplete="username"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              autoFocus
            />
          </div>
          <div>
            <label htmlFor="login-password" className={cn(FIELD_LABEL_CLASS, 'mb-1.5 block')}>
              密码
            </label>
            <div className="relative">
              <input
                id="login-password"
                name="password"
                required
                aria-invalid={missingPassword || undefined}
                aria-describedby={missingPassword ? 'login-error' : undefined}
                type={reveal ? 'text' : 'password'}
                className={cn(INPUT_CLASS, 'pr-9')}
                autoComplete="current-password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
              />
              <RevealToggle revealed={reveal} onToggle={() => setReveal((v) => !v)} noun="密码" />
            </div>
          </div>

          {(missing || error) && (
            <InlineError id="login-error">{missing ? `请填写${missing}` : error}</InlineError>
          )}

          <Button type="submit" disabled={busy} className="mt-1 w-full">
            {busy ? '登录中…' : '登录'}
          </Button>
        </form>
      </div>
    </main>
  )
}
