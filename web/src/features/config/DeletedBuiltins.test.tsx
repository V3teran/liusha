import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { DeletedBuiltins, type DeletedBuiltin } from './DeletedBuiltins'

const items: DeletedBuiltin[] = [
  { code: 'old-skill', name: '旧技能', description: '早已下线的技能' },
  { code: 'other-skill', name: '另一个', description: '也删了' },
]

describe('DeletedBuiltins 已删除的内置', () => {
  it('没有已删除的内置条目时不显示入口', () => {
    const { container } = render(<DeletedBuiltins noun="技能" items={[]} onRestore={vi.fn()} />)
    expect(container).toBeEmptyDOMElement()
  })

  it('入口按钮带条目数，打开后逐条列出名称与说明', async () => {
    const user = userEvent.setup()
    render(<DeletedBuiltins noun="技能" items={items} onRestore={vi.fn()} />)
    await user.click(screen.getByRole('button', { name: '已删除的内置（2）' }))
    expect(screen.getByText('已删除的内置技能')).toBeTruthy()
    expect(screen.getByText('旧技能')).toBeTruthy()
    expect(screen.getByText('早已下线的技能')).toBeTruthy()
    expect(screen.getByText('另一个')).toBeTruthy()
  })

  it('打开后清空列表（全部已恢复）显示空说明', async () => {
    const user = userEvent.setup()
    // 先渲染有列表的（入口可见），打开后再以空列表重渲染，抽屉保持打开
    const { rerender } = render(<DeletedBuiltins noun="技能" items={items} onRestore={vi.fn()} />)
    await user.click(screen.getByRole('button', { name: '已删除的内置（2）' }))
    rerender(<DeletedBuiltins noun="技能" items={[]} onRestore={vi.fn()} />)
    expect(screen.getByText('没有已删除的内置技能')).toBeTruthy()
  })

  it('点恢复按 code 回调，恢复期间全部恢复钮禁用', async () => {
    const user = userEvent.setup()
    const onRestore = vi.fn().mockImplementation(() => new Promise((r) => setTimeout(r, 50)))
    render(<DeletedBuiltins noun="技能" items={items} onRestore={onRestore} />)
    await user.click(screen.getByRole('button', { name: '已删除的内置（2）' }))
    await user.click(screen.getByRole('button', { name: '恢复技能「旧技能」' }))
    expect(onRestore).toHaveBeenCalledWith('old-skill')
    expect(screen.getByRole('button', { name: '恢复技能「旧技能」' }).textContent).toContain('恢复中…')
    expect((screen.getByRole('button', { name: '恢复技能「另一个」' }) as HTMLButtonElement).disabled).toBe(true)
    // 恢复完成后按钮回到「恢复」并恢复可用
    await waitFor(() =>
      expect((screen.getByRole('button', { name: '恢复技能「旧技能」' }) as HTMLButtonElement).disabled).toBe(false),
    )
  })

  it('恢复失败在抽屉里回显原因', async () => {
    const user = userEvent.setup()
    const onRestore = vi.fn().mockRejectedValue(new Error('服务返回 409'))
    render(<DeletedBuiltins noun="技能" items={items} onRestore={onRestore} />)
    await user.click(screen.getByRole('button', { name: '已删除的内置（2）' }))
    await user.click(screen.getByRole('button', { name: '恢复技能「旧技能」' }))
    expect(await screen.findByText('服务返回 409')).toBeTruthy()
  })
})
