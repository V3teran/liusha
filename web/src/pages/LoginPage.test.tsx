import { describe, expect, it, vi, beforeEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { LoginPage } from './LoginPage'
import * as authApi from '@/api/auth'
import { NetworkError } from '@/api/client'
import { useAuthStore } from '@/stores/auth'

vi.mock('@/api/auth', () => ({
  login: vi.fn(),
  logout: vi.fn(),
  me: vi.fn(),
  changePassword: vi.fn(),
}))

const mMe = authApi.me as unknown as ReturnType<typeof vi.fn>
const mLogin = authApi.login as unknown as ReturnType<typeof vi.fn>

function renderAtLogin(entry = '/login') {
  return render(
    <MemoryRouter initialEntries={[entry]}>
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route path="/" element={<div>HOME-PAGE</div>} />
        <Route path="/findings" element={<FindingsProbe />} />
      </Routes>
    </MemoryRouter>,
  )
}

function FindingsProbe() {
  return <div>FINDINGS-PAGE {useLocation().search}</div>
}

describe('LoginPage', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    useAuthStore.getState().clear()
    mMe.mockRejectedValue(new Error('GET 401'))
  })
  it('缺少必填项时定位第一个空字段，补齐后清除提示', async () => {
    const user = userEvent.setup()
    renderAtLogin()
    const submit = screen.getByRole('button', { name: '登录' })
    const name = screen.getByLabelText('用户名')
    const password = screen.getByLabelText('密码')
    await user.click(submit)
    expect(name).toHaveFocus()
    expect(name).toHaveAccessibleDescription('请填写用户名和密码')
    await user.type(name, 'admin')
    expect(name).not.toHaveAttribute('aria-invalid', 'true')
    await user.click(submit)
    expect(password).toHaveFocus()
    expect(password).toHaveAttribute('aria-invalid', 'true')
    await user.type(password, 'abc')
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(mLogin).not.toHaveBeenCalled()
  })

  it('登录失败内联展示后端错误', async () => {
    mLogin.mockRejectedValue(new Error('POST 401: 用户名或密码错误'))
    renderAtLogin()

    const user = userEvent.setup()
    await waitFor(() => expect(screen.getByLabelText('用户名')).toBeInTheDocument())
    expect(screen.queryByLabelText('确认密码')).not.toBeInTheDocument()

    await user.type(screen.getByLabelText('用户名'), 'admin')
    await user.type(screen.getByLabelText('密码'), 'wrong-pass-x')
    await user.click(screen.getByRole('button', { name: '登录' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('用户名或密码错误')
    expect(mLogin).toHaveBeenCalledWith('admin', 'wrong-pass-x')
  })
  it('登录成功写入账号态并跳主页', async () => {
    mLogin.mockResolvedValue({ username: 'admin' })
    renderAtLogin()

    const user = userEvent.setup()
    await waitFor(() => expect(screen.getByLabelText('用户名')).toBeInTheDocument())
    await user.type(screen.getByLabelText('用户名'), 'admin')
    await user.type(screen.getByLabelText('密码'), 'correct-pass')
    await user.click(screen.getByRole('button', { name: '登录' }))

    await waitFor(() => expect(screen.getByText('HOME-PAGE')).toBeInTheDocument())
    expect(useAuthStore.getState().username).toBe('admin')
  })
  it('后端不可达时展示统一连接提示，不裸露浏览器报错', async () => {
    mLogin.mockRejectedValue(new NetworkError())
    renderAtLogin()

    const user = userEvent.setup()
    await waitFor(() => expect(screen.getByLabelText('用户名')).toBeInTheDocument())
    await user.type(screen.getByLabelText('用户名'), 'admin')
    await user.type(screen.getByLabelText('密码'), 'whatever-x')
    await user.click(screen.getByRole('button', { name: '登录' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('连不上服务')
  })
  // 守卫 / 会话过期跳来时带着原来要去的页面：登录后回到那里
  it('登录成功回到 ?next= 指向的站内页面', async () => {
    mLogin.mockResolvedValue({ username: 'admin' })
    renderAtLogin('/login?next=%2Ffindings%3Fselected%3Df-1')
    const user = userEvent.setup()
    await waitFor(() => expect(screen.getByLabelText('用户名')).toBeInTheDocument())
    await user.type(screen.getByLabelText('用户名'), 'admin')
    await user.type(screen.getByLabelText('密码'), 'correct-pass')
    await user.click(screen.getByRole('button', { name: '登录' }))
    expect(await screen.findByText('FINDINGS-PAGE ?selected=f-1')).toBeInTheDocument()
  })

  it('?next= 指向外站时回主页（防开放重定向）', async () => {
    mMe.mockResolvedValue({ username: 'admin' })
    renderAtLogin('/login?next=%2F%2Fevil.test')
    await waitFor(() => expect(screen.getByText('HOME-PAGE')).toBeInTheDocument())
  })

  it('已有会话直达登录页时，先恢复账号再回主页', async () => {
    useAuthStore.getState().signOut()
    mMe.mockResolvedValue({ username: 'admin' })
    renderAtLogin()

    await waitFor(() => expect(screen.getByText('HOME-PAGE')).toBeInTheDocument())
    expect(useAuthStore.getState()).toMatchObject({ status: 'authenticated', username: 'admin' })
  })
})
