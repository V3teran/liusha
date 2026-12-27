import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { ConfigDrawer, Field, type DrawerTab } from './ConfigDrawer'

const tabs: DrawerTab[] = [
  { value: 'base', label: '基本', content: <p>基本内容</p> },
  { value: 'skills', label: '技能', content: <p>技能内容</p> },
]

// 用受控 open 的宿主驱动「关闭再打开」的路径
function Host(props: Partial<Parameters<typeof ConfigDrawer>[0]> = {}) {
  const [open, setOpen] = useState(true)
  const base = {
    open,
    title: '编辑技能',
    tabs,
    onOpenChange: setOpen,
    onSave: vi.fn(),
    ...props,
  }
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        重开
      </button>
      <ConfigDrawer {...base} />
    </>
  )
}

describe('ConfigDrawer 配置编辑抽屉', () => {
  it('打开时显示标题、分页与当前分页内容', () => {
    render(<Host />)
    expect(screen.getByText('编辑技能')).toBeTruthy()
    expect(screen.getByRole('tab', { name: '基本' })).toBeTruthy()
    expect(screen.getByText('基本内容')).toBeTruthy()
    // 未选中的分页内容不渲染
    expect(screen.queryByText('技能内容')).not.toBeInTheDocument()
  })

  it('点分页切换内容', async () => {
    const user = userEvent.setup()
    render(<Host />)
    await user.click(screen.getByRole('tab', { name: '技能' }))
    expect(screen.getByText('技能内容')).toBeVisible()
    expect(screen.queryByText('基本内容')).not.toBeInTheDocument()
  })

  it('每次打开都回到第一个分页', async () => {
    const user = userEvent.setup()
    render(<Host />)
    await user.click(screen.getByRole('tab', { name: '技能' }))
    await user.click(screen.getByRole('button', { name: '关闭' }))
    await user.click(screen.getByRole('button', { name: '重开' }))
    expect(screen.getByText('基本内容')).toBeVisible()
    expect(screen.queryByText('技能内容')).not.toBeInTheDocument()
  })

  it('点关闭钮向 onOpenChange 报告关闭', async () => {
    const user = userEvent.setup()
    const onOpenChange = vi.fn()
    render(<Host onOpenChange={onOpenChange} />)
    await user.click(screen.getByRole('button', { name: '关闭' }))
    expect(onOpenChange).toHaveBeenCalledWith(false)
  })

  it('没传 onDelete 时不出现删除钮', () => {
    render(<Host />)
    expect(screen.queryByRole('button', { name: '删除' })).not.toBeInTheDocument()
  })

  it('传了 onDelete 出现删除钮并回调', async () => {
    const user = userEvent.setup()
    const onDelete = vi.fn()
    render(<Host onDelete={onDelete} />)
    await user.click(screen.getByRole('button', { name: '删除' }))
    expect(onDelete).toHaveBeenCalled()
  })

  it('保存中按钮写保存中…并禁用删除与保存', () => {
    const onSave = vi.fn()
    render(<Host saving onDelete={vi.fn()} onSave={onSave} />)
    expect(screen.getByRole('button', { name: '保存中…' })).toBeTruthy()
    expect((screen.getByRole('button', { name: '保存中…' }) as HTMLButtonElement).disabled).toBe(true)
    expect((screen.getByRole('button', { name: '删除' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('表单未过校验（saveDisabled）时保存禁用，通过时回调', async () => {
    const user = userEvent.setup()
    const onSave = vi.fn()
    const { rerender } = render(<Host onSave={onSave} saveDisabled />)
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(true)
    rerender(<Host onSave={onSave} />)
    await user.click(screen.getByRole('button', { name: '保存' }))
    expect(onSave).toHaveBeenCalled()
  })

  it('Field 的标签与输入关联，hint 随标签显示，aside 在标签外', () => {
    render(
      <Field label="名称" hint="至多 40 字" aside={<button type="button">恢复出厂</button>}>
        <input defaultValue="" />
      </Field>,
    )
    // 标签与 hint 是两个 span，整段文本连在一起
    const input = screen.getByLabelText(/名称.*至多 40 字/)
    expect(input).toBeTruthy()
    // aside 里的按钮不在 label 内：点它不会转发给控件（无障碍语义分开）
    expect(screen.getByRole('button', { name: '恢复出厂' }).closest('label')).toBeNull()
  })
})
