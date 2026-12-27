import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { UserMenu } from './UserMenu'
import { logout } from '@/api/auth'
import { useAuthStore } from '@/stores/auth'

vi.mock('@/api/auth', () => ({ logout: vi.fn(async () => undefined) }))
const mockLogout = vi.mocked(logout)

function renderMenu() {
  return render(
    <MemoryRouter initialEntries={['/']}>
      <Routes>
        <Route path="/login" element={<p>登录页</p>} />
        <Route path="*" element={<UserMenu collapsed={false} />} />
      </Routes>
    </MemoryRouter>,
  )
}

async function openMenu() {
  const user = userEvent.setup()
  renderMenu()
  await user.click(screen.getByRole('button', { name: '账号 admin' }))
  // Radix 把 Content 的 aria-labelledby 指到触发器：菜单的可访问名跟着触发器走（aria-label 被盖过）
  const menu = await screen.findByRole('menu', { name: '账号 admin' })
  expect(menu.getAttribute('aria-label')).toBe('账号菜单')
  return { user, menu }
}

describe('UserMenu 侧栏账号菜单', () => {
  beforeEach(() => {
    mockLogout.mockReset()
    mockLogout.mockResolvedValue(undefined)
    useAuthStore.setState({ status: 'authenticated', username: 'admin' })
  })

  it('头像入口的可访问名带上账号名；收起时悬停也给账号名', () => {
    const expanded = render(
      <MemoryRouter>
        <UserMenu collapsed={false} />
      </MemoryRouter>,
    )
    expect(within(expanded.container).getByRole('button', { name: '账号 admin' }).getAttribute('title')).toBeNull()

    const collapsed = render(
      <MemoryRouter>
        <UserMenu collapsed />
      </MemoryRouter>,
    )
    expect(within(collapsed.container).getByRole('button', { name: '账号 admin' }).getAttribute('title')).toBe('admin')
  })

  it('菜单里看得到账号名与身份，两个入口各就各位', async () => {
    const { menu } = await openMenu()
    expect(within(menu).getByText('admin')).toBeInTheDocument()
    expect(within(menu).getByText('管理员')).toBeInTheDocument()
    expect(within(menu).getByRole('menuitem', { name: '修改密码' })).toBeInTheDocument()
    expect(within(menu).getByRole('menuitem', { name: '退出登录' })).toBeInTheDocument()
  })

  it('退出登录：吊销会话、清掉账号态、回登录页', async () => {
    const { user } = await openMenu()
    await user.click(screen.getByRole('menuitem', { name: '退出登录' }))
    await waitFor(() => expect(mockLogout).toHaveBeenCalledTimes(1))
    await screen.findByText('登录页')
    expect(useAuthStore.getState().status).toBe('anonymous')
    expect(useAuthStore.getState().username).toBe('')
  })

  it('吊销请求失败也照常回登录页：会话可能早已失效，留在原页没有意义', async () => {
    mockLogout.mockRejectedValueOnce(new Error('会话已失效'))
    const { user } = await openMenu()
    await user.click(screen.getByRole('menuitem', { name: '退出登录' }))
    await screen.findByText('登录页')
    expect(useAuthStore.getState().status).toBe('anonymous')
  })

  it('退出请求在途：期间再开菜单，入口已禁用并写成「退出中…」，不会发出第二笔', async () => {
    mockLogout.mockReturnValue(new Promise(() => {}))
    const { user } = await openMenu()
    await user.click(screen.getByRole('menuitem', { name: '退出登录' }))
    await waitFor(() => expect(mockLogout).toHaveBeenCalledTimes(1))
    // 菜单已收起；请求还没回来时再打开，退出入口是禁用的「退出中…」
    await user.click(screen.getByRole('button', { name: '账号 admin' }))
    const item = await screen.findByRole('menuitem', { name: '退出中…' })
    expect(item.getAttribute('aria-disabled')).toBe('true')
    await user.click(item)
    expect(mockLogout).toHaveBeenCalledTimes(1)
  })

  it('修改密码打开修改密码弹层', async () => {
    const { user } = await openMenu()
    await user.click(screen.getByRole('menuitem', { name: '修改密码' }))
    expect(await screen.findByRole('dialog', { name: '修改密码' })).toBeInTheDocument()
  })
})
