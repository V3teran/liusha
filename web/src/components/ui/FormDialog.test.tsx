import { render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { ReactNode } from 'react'
import { FormDialog } from './FormDialog'

// 打开时焦点的去处（focusFirstField）：第一个字段，不是标题栏的关闭按钮。

function mount(children: ReactNode) {
  return render(
    <FormDialog open onOpenChange={vi.fn()} title="调整目标" submitLabel="确认调整" canSubmit pending={false} onSubmit={vi.fn()}>
      {children}
    </FormDialog>,
  )
}

describe('FormDialog 打开时的焦点', () => {
  it('落在第一个字段上，不在关闭按钮上；带着内容打开的，插入点在末尾', async () => {
    mount(
      <>
        <textarea aria-label="目标" defaultValue="测试本地靶机的登录页" />
        <input aria-label="备注" />
      </>,
    )
    const goal = screen.getByRole('textbox', { name: '目标' }) as HTMLTextAreaElement
    await waitFor(() => expect(document.activeElement).toBe(goal))
    expect(goal.selectionStart).toBe(goal.value.length)
    expect(goal.selectionEnd).toBe(goal.value.length)
  })

  it('跳过隐藏与禁用的字段', async () => {
    mount(
      <>
        <input type="hidden" name="id" value="x" />
        <input aria-label="只读名称" disabled />
        <select aria-label="范围">
          <option>全部</option>
        </select>
      </>,
    )
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('combobox', { name: '范围' })))
  })

  it('字段自带 autoFocus 时以它为准', async () => {
    mount(
      <>
        <input aria-label="名称" />
        <textarea aria-label="内容" autoFocus />
      </>,
    )
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('textbox', { name: '内容' })))
  })

  it('没有字段时照常落在弹层里第一个可聚焦的元素上', async () => {
    mount(<p>确认要这样做吗？</p>)
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: '关闭' })))
  })
})
