import { create } from 'zustand'
import * as authApi from '@/api/auth'

/**
 * 登录态全局存储。
 *
 * checking 是首屏探测，authenticated 带账号名。未登录时由路由守卫跳登录页：
 * anonymous 保留原去处，signedOut 是用户主动退出，不把刚才的页面带给下次登录。
 * 会话本身在 HttpOnly Cookie 里，前端不经手 token。
 */

type AuthStatus = 'checking' | 'authenticated' | 'anonymous' | 'signedOut'

interface AuthState {
  status: AuthStatus
  username: string
  /** 首屏探测当前会话；失败交给路由守卫处理。 */
  bootstrap(): Promise<void>
  setAccount(username: string): void
  signOut(): void
  clear(): void
}

export const useAuthStore = create<AuthState>((set, get) => ({
  status: 'checking',
  username: '',
  async bootstrap() {
    const initial = get()
    if (initial.status !== 'checking') return
    // 探测期间已经登录或退出，以用户的操作为准。
    try {
      const me = await authApi.me()
      if (get() === initial) initial.setAccount(me.username)
    } catch {
      if (get() === initial) initial.clear()
    }
  },
  setAccount(username) {
    set({ status: 'authenticated', username })
  },
  signOut() {
    set({ status: 'signedOut', username: '' })
  },
  clear() {
    set({ status: 'anonymous', username: '' })
  },
}))
