import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ApprovalRule } from '@/api/governance'
import { batchApprovalRules } from '@/api/governance'
import { ApiError } from '@/api/client'
import { ConfirmHost } from '@/components/ui/confirm'
import { useToastStore } from '@/components/ui/toast'
import { ApprovalRuleBatchBar } from './ApprovalRuleBatchBar'

// 只替换批量提交的接口，hooks 与确认弹层照常用真的
vi.mock('@/api/governance', async (importOriginal) => ({ ...(await importOriginal<typeof import('@/api/governance')>()), batchApprovalRules: vi.fn() }))
const mBatch = batchApprovalRules as unknown as ReturnType<typeof vi.fn>

function rule(id: string, over: Partial<ApprovalRule> = {}): ApprovalRule {
  return {
    id,
    code: id.toUpperCase(),
    name: `规则 ${id}`,
    description: '',
    triggers: [],
    scenarios: null,
    enabled: true,
    builtin: false,
    modified: false,
    deleted: false,
    created_at: '',
    updated_at: '',
    ...over,
  }
}

const builtin = rule('h1', { code: 'H1', builtin: true })
const builtin2 = rule('h2', { code: 'H2', builtin: true })
const custom = rule('c1', { code: 'C1' })

function renderBar(rules: ApprovalRule[], selected: ApprovalRule[]) {
  const props = {
    rules,
    selected,
    onSelectAll: vi.fn(),
    onDone: vi.fn(),
  }
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const view = render(
    <QueryClientProvider client={qc}>
      <ApprovalRuleBatchBar {...props} />
      <ConfirmHost />
    </QueryClientProvider>,
  )
  const rerender = (nextSelected: ApprovalRule[]) =>
    view.rerender(
      <QueryClientProvider client={qc}>
        <ApprovalRuleBatchBar {...props} selected={nextSelected} />
        <ConfirmHost />
      </QueryClientProvider>,
    )
  return { props, rerender }
}

const lastToast = () => useToastStore.getState().items.at(-1)

describe('审批规则的批量操作条', () => {
  beforeEach(() => {
    mBatch.mockReset().mockResolvedValue(2)
  })

  it('没有选中任何规则时只有全选框，不出现批量操作', () => {
    renderBar([builtin, custom], [])
    expect(screen.getByRole('checkbox')).toBeInTheDocument()
    expect(screen.getByText('全选')).toBeInTheDocument()
    expect(screen.queryByRole('toolbar', { name: '批量操作' })).not.toBeInTheDocument()
  })

  it('全选框反映选中状态：全部选中勾上、部分选中半选，文字写明已选几条', () => {
    const { rerender } = renderBar([builtin, custom], [builtin])
    const box = screen.getByRole('checkbox') as HTMLInputElement
    expect(box.checked).toBe(false)
    expect(box.indeterminate).toBe(true)
    expect(screen.getByText('已选 1 条')).toBeInTheDocument()

    rerender([builtin, custom])
    const all = screen.getByRole('checkbox') as HTMLInputElement
    expect(all.checked).toBe(true)
    expect(all.indeterminate).toBe(false)
  })

  it('点全选把状态报给调用方', async () => {
    const { props } = renderBar([builtin, custom], [])
    await userEvent.click(screen.getByRole('checkbox'))
    expect(props.onSelectAll).toHaveBeenCalledWith(true)
  })

  it('启用与停用整批提交选中规则的编号，成功后报出条数并收尾', async () => {
    const { props } = renderBar([builtin, custom], [builtin, custom])
    await userEvent.click(screen.getByRole('button', { name: '启用' }))
    await waitFor(() => expect(mBatch).toHaveBeenCalledWith(['h1', 'c1'], 'enable'))
    await waitFor(() => expect(lastToast()?.message).toBe('已启用 2 条'))
    expect(props.onDone).toHaveBeenCalled()

    await userEvent.click(screen.getByRole('button', { name: '停用' }))
    await waitFor(() => expect(mBatch).toHaveBeenCalledWith(['h1', 'c1'], 'disable'))
  })

  it('失败时报出原因，不收尾', async () => {
    mBatch.mockRejectedValue(new ApiError('POST', 409, '启用超出合计上限'))
    const { props } = renderBar([builtin, custom], [builtin, custom])
    await userEvent.click(screen.getByRole('button', { name: '启用' }))
    await waitFor(() => expect(lastToast()?.message).toBe('启用超出合计上限'))
    expect(lastToast()?.tone).toBe('error')
    expect(props.onDone).not.toHaveBeenCalled()
  })

  it('删除先确认：内置与自建分开交代，确认后才提交', async () => {
    const { props } = renderBar([builtin, builtin2, custom], [builtin, custom])
    await userEvent.click(screen.getByRole('button', { name: '删除' }))
    const dialog = await screen.findByRole('alertdialog', { name: '删除 2 条审批规则？' })
    expect(dialog.textContent).toContain('1 条内置规则可在「已删除的内置规则」中恢复')
    expect(dialog.textContent).toContain('1 条自建规则删除后不可恢复')

    await userEvent.click(screen.getByRole('button', { name: '确认删除' }))
    await waitFor(() => expect(mBatch).toHaveBeenCalledWith(['h1', 'c1'], 'delete'))
    await waitFor(() => expect(lastToast()?.message).toBe('已删除 2 条'))
    expect(props.onDone).toHaveBeenCalled()
  })

  it('只选内置时确认里不说自建的事；取消删除不提交', async () => {
    renderBar([builtin, builtin2], [builtin])
    await userEvent.click(screen.getByRole('button', { name: '删除' }))
    const dialog = await screen.findByRole('alertdialog')
    expect(dialog.textContent).not.toContain('自建')
    await userEvent.click(screen.getByRole('button', { name: '取消' }))
    expect(mBatch).not.toHaveBeenCalled()
  })
})
