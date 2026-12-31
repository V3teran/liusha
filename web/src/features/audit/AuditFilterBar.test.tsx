import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { AuditFilters } from '@/api/audit'
import { AuditFilterBar } from './AuditFilterBar'

const filters: AuditFilters = { action: '', start: '', end: '' }

function renderBar(over: Partial<Parameters<typeof AuditFilterBar>[0]> = {}) {
  const props = {
    filters,
    actions: ['task.create', 'auth.login', 'skill.delete'],
    search: '',
    onSearchChange: vi.fn(),
    onChange: vi.fn(),
    onReset: vi.fn(),
    onRefresh: vi.fn(),
    ...over,
  }
  render(<AuditFilterBar {...props} />)
  return props
}

describe('AuditFilterBar 审计筛选栏', () => {
  it('操作下拉以中文名列出词表，选择后回调', async () => {
    const user = userEvent.setup()
    const props = renderBar()
    const select = screen.getByRole('combobox', { name: '按操作筛选' }) as HTMLSelectElement
    expect(select.value).toBe('')
    // 词表项显示中文名
    const options = Array.from(select.options).map((o) => o.textContent ?? '')
    expect(options).toContain('创建任务')
    expect(options).toContain('登录')
    await user.selectOptions(select, 'task.create')
    expect(props.onChange).toHaveBeenCalledWith({ ...filters, action: 'task.create' })
  })

  it('搜索词停顿后经防抖交给上层', async () => {
    const props = renderBar()
    const input = screen.getByRole('textbox', { name: '按操作者筛选' })
    const user = userEvent.setup()
    await user.type(input, 'admin')
    await waitFor(() => expect(props.onSearchChange).toHaveBeenCalledWith('admin'), { timeout: 1500 })
  })

  it('回车立即提交输入框里还没生效的词', async () => {
    const props = renderBar()
    const input = screen.getByRole('textbox', { name: '按操作者筛选' })
    const user = userEvent.setup({ delay: null })
    // 打满四个字后马上回车：不等防抖（300ms），词现在就交出去
    await user.type(input, 'admin')
    await user.keyboard('{Enter}')
    expect(props.onSearchChange).toHaveBeenCalledWith('admin')
  })

  it('时间范围起止改变随 onChange 带出', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    renderBar({ onChange })
    // 起止输入在时间弹层里，先点开
    await user.click(screen.getByRole('button', { name: /操作时间：/ }))
    await user.type(screen.getByLabelText('操作时间起'), '2026-05-01T08:00')
    const arg = onChange.mock.calls.at(-1)![0] as AuditFilters
    expect(arg.start).toContain('2026-05-01T08:00')
    expect(arg.end).toBe('')
  })

  it('有筛选生效时出现清空筛选，点击回调', async () => {
    const user = userEvent.setup()
    const props = renderBar({ filters: { action: 'task.create', start: '', end: '' } })
    await user.click(screen.getByRole('button', { name: /清空筛选/ }))
    expect(props.onReset).toHaveBeenCalled()
  })

  it('清空筛选同时丢弃尚未提交的搜索草稿', async () => {
    const user = userEvent.setup({ delay: null })
    const props = renderBar({ filters: { ...filters, action: 'task.create' } })
    const input = screen.getByRole('textbox', { name: '按操作者筛选' })
    await user.type(input, '草稿')
    await user.click(screen.getByRole('button', { name: '清空筛选' }))
    expect(input).toHaveValue('')
    expect(props.onSearchChange).not.toHaveBeenCalled()
  })

  it('没有筛选生效时没有清空筛选', () => {
    renderBar()
    expect(screen.queryByRole('button', { name: /清空筛选/ })).not.toBeInTheDocument()
  })

  it('刷新钮按当前筛选重取，附属区照常渲染', async () => {
    const user = userEvent.setup()
    const props = renderBar({ trailing: <span>共 3 条</span> })
    await user.click(screen.getByRole('button', { name: '刷新' }))
    expect(props.onRefresh).toHaveBeenCalled()
    expect(screen.getByText('共 3 条')).toBeTruthy()
  })
})
