import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ApprovalRule } from '@/api/governance'
import { restoreApprovalRule } from '@/api/governance'
import { ApiError } from '@/api/client'
import { useToastStore } from '@/components/ui/toast'
import { DeletedBuiltinRules } from './DeletedBuiltinRules'

// 只替换恢复接口；列表排布与按钮的禁用态照组件真身测
vi.mock('@/api/governance', async (importOriginal) => ({ ...(await importOriginal<typeof import('@/api/governance')>()), restoreApprovalRule: vi.fn() }))
const mRestore = restoreApprovalRule as unknown as ReturnType<typeof vi.fn>

function rule(over: Partial<ApprovalRule> = {}): ApprovalRule {
  return {
    id: 'h1',
    code: 'H1',
    name: '删除类请求',
    description: '删除数据的操作要先问人',
    triggers: [],
    scenarios: null,
    enabled: true,
    builtin: true,
    modified: false,
    deleted: true,
    created_at: '',
    updated_at: '',
    ...over,
  }
}

const lastToast = () => useToastStore.getState().items.at(-1)

describe('已删除的内置规则', () => {
  beforeEach(() => {
    mRestore.mockReset().mockResolvedValue(undefined)
  })

  it('每一列写出编号、名称、说明，各带一个恢复按钮；空列表只有标题', () => {
    const { rerender } = render(
      <QueryClientProvider client={new QueryClient()}>
        <DeletedBuiltinRules rules={[rule(), rule({ id: 'h2', code: 'H2', name: '高危命令' })]} />
      </QueryClientProvider>,
    )
    expect(screen.getByRole('region', { name: '已删除的内置规则' })).toBeInTheDocument()
    expect(screen.getByLabelText('已删除的审批规则 H1').textContent).toContain('删除数据的操作要先问人')
    expect(screen.getAllByRole('button', { name: '恢复' })).toHaveLength(2)

    rerender(
      <QueryClientProvider client={new QueryClient()}>
        <DeletedBuiltinRules rules={[]} />
      </QueryClientProvider>,
    )
    expect(screen.getByText('已删除的内置规则')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '恢复' })).toBeNull()
  })

  it('点恢复提交那一条的编号，成功报出规则编号', async () => {
    const user = userEvent.setup()
    render(
      <QueryClientProvider client={new QueryClient()}>
        <DeletedBuiltinRules rules={[rule({ id: 'h9', code: 'H9' })]} />
      </QueryClientProvider>,
    )
    await user.click(screen.getByRole('button', { name: '恢复' }))
    await waitFor(() => expect(mRestore).toHaveBeenCalledWith('h9'))
    await waitFor(() => expect(lastToast()?.message).toBe('H9 已恢复'))
  })

  it('恢复失败报出原因', async () => {
    const user = userEvent.setup()
    mRestore.mockRejectedValue(new ApiError('POST', 409, '同名规则已存在'))
    render(
      <QueryClientProvider client={new QueryClient()}>
        <DeletedBuiltinRules rules={[rule()]} />
      </QueryClientProvider>,
    )
    await user.click(screen.getByRole('button', { name: '恢复' }))
    await waitFor(() => expect(lastToast()?.message).toBe('同名规则已存在'))
    expect(lastToast()?.tone).toBe('error')
  })
})
