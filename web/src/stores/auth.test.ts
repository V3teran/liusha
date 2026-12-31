import { beforeEach, describe, expect, it, vi } from 'vitest'
import * as authApi from '@/api/auth'
import { useAuthStore } from './auth'

// authApi.me 打桩：控制首屏探测的结果和返回时机。
vi.mock('@/api/auth', () => ({ me: vi.fn() }))

const meMock = vi.mocked(authApi.me)

function state() {
  return useAuthStore.getState()
}

describe('登录状态', () => {
  beforeEach(() => {
    // 每个用例从 checking 起点开始（store 是模块级单例）
    useAuthStore.setState({ status: 'checking', username: '' })
    meMock.mockReset()
  })

  it('初始为 checking（应用启动防内容闪现）', () => {
    expect(state().status).toBe('checking')
    expect(state().username).toBe('')
  })

  it('bootstrap：me 成功 → authenticated 带账号名', async () => {
    meMock.mockResolvedValue({ username: 'admin' })
    await state().bootstrap()
    expect(state().status).toBe('authenticated')
    expect(state().username).toBe('admin')
  })

  it('bootstrap：me 失败 → anonymous 兜底（守卫渲染登录页而非白屏）', async () => {
    meMock.mockRejectedValue(new Error('401'))
    await state().bootstrap()
    expect(state().status).toBe('anonymous')
    expect(state().username).toBe('')
  })

  it('主动退出后，迟到的探测不能恢复账号', async () => {
    meMock.mockResolvedValue({ username: 'admin' })
    const pending = state().bootstrap()
    state().signOut()
    await pending
    expect(state().username).toBe('')
    expect(state().status).toBe('signedOut')
  })

  it('setAccount 写入登录后的账号态', () => {
    state().setAccount('ops')
    expect(state().status).toBe('authenticated')
    expect(state().username).toBe('ops')
  })

  it('会话失效时清为匿名，保留登录后返回的去处', () => {
    state().setAccount('ops')
    state().clear()
    expect(state().status).toBe('anonymous')
    expect(state().username).toBe('')
  })
})
