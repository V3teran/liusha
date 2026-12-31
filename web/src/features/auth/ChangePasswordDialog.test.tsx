import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import * as authApi from '@/api/auth'
import { ApiError } from '@/api/client'
import { ChangePasswordDialog } from './ChangePasswordDialog'

// changePassword 打桩：校验分支由表单驱动，成功分支展示确认文案。
vi.mock('@/api/auth', () => ({ changePassword: vi.fn() }))
const changeMock = vi.mocked(authApi.changePassword)



// 对话框依赖路由（成功后回登录页）。
function renderDialog() {
  return render(
    <MemoryRouter>
      <ChangePasswordDialog open onOpenChange={() => {}} />
    </MemoryRouter>,
  )
}

async function fill(a: { current: string; next: string; confirm: string }) {
  const user = userEvent.setup()
  await user.type(screen.getByLabelText('当前密码'), a.current)
  await user.type(screen.getByLabelText('新密码'), a.next)
  await user.type(screen.getByLabelText('确认新密码'), a.confirm)
  await user.click(screen.getByRole('button', { name: '确认修改' }))
}

describe('ChangePasswordDialog 修改密码', () => {
  beforeEach(() => {
    changeMock.mockReset()
  })

  it('渲染三个密码字段与提交按钮', () => {
    renderDialog()
    expect(screen.getByLabelText('当前密码')).toBeInTheDocument()
    expect(screen.getByLabelText('新密码')).toBeInTheDocument()
    expect(screen.getByLabelText('确认新密码')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '确认修改' })).toBeInTheDocument()
  })

  it('缺字段给中文提示', async () => {
    renderDialog()
    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: '确认修改' }))
    expect(screen.getByText('请填写全部字段')).toBeInTheDocument()
    expect(screen.getByLabelText('当前密码')).toHaveFocus()
    expect(screen.getByLabelText('当前密码')).toHaveAccessibleDescription('请填写全部字段')
  })

  it.each([
    ['过短', { current: 'cur-pass', next: '短', confirm: '短' }, '新密码至少 8 字节'],
    ['过长', { current: 'cur-pass', next: 'a'.repeat(73), confirm: 'a'.repeat(73) }, '新密码至多 72 字节'],
    ['与当前相同', { current: 'brand-new-pass', next: 'brand-new-pass', confirm: 'brand-new-pass' }, '新密码不能与当前密码相同'],
    ['两次不一致', { current: 'cur-pass', next: 'brand-new-pass', confirm: 'different-pass' }, '两次输入的新密码不一致'],
  ])('新密码%s的文案 %s', async (_name, values, message) => {
    renderDialog()
    const user = userEvent.setup()
    await user.type(screen.getByLabelText('当前密码'), values.current)
    await user.type(screen.getByLabelText('新密码'), values.next)
    await user.type(screen.getByLabelText('确认新密码'), values.confirm)
    await user.click(screen.getByRole('button', { name: '确认修改' }))
    expect(screen.getByText(message)).toBeInTheDocument()
    const invalid = screen.getByLabelText(values.next !== values.confirm ? '确认新密码' : '新密码')
    expect(invalid).toHaveFocus()
    expect(invalid).toHaveAccessibleDescription(message)
    expect(changeMock).not.toHaveBeenCalled()
  })

  it('提交成功展示确认文案（会话已吊销，随后回登录页）', async () => {
    changeMock.mockResolvedValue(undefined)
    renderDialog()
    await fill({ current: 'cur-pass', next: 'brand-new-pass', confirm: 'brand-new-pass' })
    expect(await screen.findByText(/密码已修改/)).toBeInTheDocument()
    expect(changeMock).toHaveBeenCalledWith('cur-pass', 'brand-new-pass')
  })

  it('提交失败展示后端中文原因', async () => {
    // 真实形状：client 层抛 ApiError，errorText 取 detail（后端中文原因）
    changeMock.mockRejectedValue(new ApiError('PUT', 400, '当前密码不正确'))
    renderDialog()
    await fill({ current: 'wrong', next: 'brand-new-pass', confirm: 'brand-new-pass' })
    expect(await screen.findByText('当前密码不正确')).toBeInTheDocument()
  })
})
