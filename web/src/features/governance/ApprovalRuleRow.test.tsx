import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider, type UseQueryResult } from '@tanstack/react-query'
import type { ApprovalRule } from '@/api/governance'
import { deleteApprovalRule, updateApprovalRule } from '@/api/governance'
import { ApiError } from '@/api/client'
import { ConfirmHost } from '@/components/ui/confirm'
import { useToastStore } from '@/components/ui/toast'
import { ApprovalRuleRow } from './ApprovalRuleRow'

// 只替换请求出口与场景名册；触发条件的读法（describeTriggers）照常用真的
vi.mock('@/api/governance', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/api/governance')>()),
  updateApprovalRule: vi.fn(),
  deleteApprovalRule: vi.fn(),
}))
vi.mock('@/features/scenarios/useScenarioQueries', () => ({
  useScenarioOptions: () =>
    ({ data: [{ code: 'ctf', name: 'CTF 实战' }] }) as unknown as UseQueryResult<{ code: string; name: string }[]>,
}))
const mUpdate = updateApprovalRule as unknown as ReturnType<typeof vi.fn>
const mDelete = deleteApprovalRule as unknown as ReturnType<typeof vi.fn>

function rule(over: Partial<ApprovalRule> = {}): ApprovalRule {
  return {
    id: 'r1',
    code: 'H9',
    name: '删除类请求',
    description: '删除数据的命令要先问人',
    triggers: [{ tool: 'command_run', conditions: [{ field: 'command', match: 'contains', values: ['rm -rf'] }] }],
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

function renderRow(r: ApprovalRule, over: { checked?: boolean; onCheck?: (on: boolean) => void; onEdit?: () => void } = {}) {
  const props = { checked: false, onCheck: vi.fn(), onEdit: vi.fn(), ...over }
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <ApprovalRuleRow rule={r} {...props} />
      <ConfirmHost />
    </QueryClientProvider>,
  )
  return props
}

const lastToast = () => useToastStore.getState().items.at(-1)

describe('审批规则行', () => {
  beforeEach(() => {
    mUpdate.mockReset().mockResolvedValue(rule())
    mDelete.mockReset().mockResolvedValue(undefined)
  })

  it('写出编号、名称、说明与触发条件的读法；内置标内置，被改过的还标已自定义', () => {
    renderRow(rule({ builtin: true, modified: true }))
    expect(screen.getByLabelText('审批规则 H9').textContent).toContain('H9')
    expect(screen.getByText('删除类请求')).toBeInTheDocument()
    expect(screen.getByText('删除数据的命令要先问人')).toBeInTheDocument()
    expect(screen.getByText('command_run 的 command 包含 rm -rf')).toBeInTheDocument()
    expect(screen.getByText('内置')).toBeInTheDocument()
    expect(screen.getByText('已自定义')).toBeInTheDocument()
  })

  it('自建规则不标内置', () => {
    renderRow(rule())
    expect(screen.queryByText('内置')).toBeNull()
    expect(screen.queryByText('已自定义')).toBeNull()
  })

  it('限定场景的规则按名册写场景名，名册里没有的照编号写', () => {
    renderRow(rule({ scenarios: ['ctf', 'other'] }))
    expect(screen.getByText('仅限：CTF 实战、other')).toBeInTheDocument()
  })

  it('开关切换只改启用：提交同一份内容、成功报出编号', async () => {
    const user = userEvent.setup()
    renderRow(rule({ enabled: true }))
    await user.click(screen.getByRole('switch', { name: '停用 H9' }))
    await waitFor(() =>
      expect(mUpdate).toHaveBeenCalledWith('r1', {
        name: '删除类请求',
        description: '删除数据的命令要先问人',
        triggers: rule().triggers,
        scenarios: null,
        enabled: false,
      }),
    )
    await waitFor(() => expect(lastToast()?.message).toBe('H9 已停用'))
  })

  it('切换失败报出原因', async () => {
    const user = userEvent.setup()
    mUpdate.mockRejectedValue(new ApiError('PUT', 409, '规则已被别人改过'))
    renderRow(rule())
    await user.click(screen.getByRole('switch', { name: '停用 H9' }))
    await waitFor(() => expect(lastToast()?.message).toBe('规则已被别人改过'))
    expect(lastToast()?.tone).toBe('error')
  })

  it('勾选与编辑直接报给调用方', async () => {
    const user = userEvent.setup()
    const props = renderRow(rule(), { checked: false })
    await user.click(screen.getByRole('checkbox', { name: '选中 H9' }))
    expect(props.onCheck).toHaveBeenCalledWith(true)
    await user.click(screen.getByRole('button', { name: '编辑' }))
    expect(props.onEdit).toHaveBeenCalledTimes(1)
  })

  it('删除先确认：自建说不可恢复，内置说可恢复；确认后才提交', async () => {
    const user = userEvent.setup()
    renderRow(rule({ builtin: true, modified: false }))
    await user.click(screen.getByRole('button', { name: '删除' }))
    const dialog = await screen.findByRole('alertdialog', { name: '删除审批规则 H9「删除类请求」？' })
    expect(dialog.textContent).toContain('可在「已删除的内置规则」中恢复')

    await user.click(screen.getByRole('button', { name: '确认删除' }))
    await waitFor(() => expect(mDelete).toHaveBeenCalledWith('r1'))
  })

  it('取消删除不提交', async () => {
    const user = userEvent.setup()
    renderRow(rule())
    await user.click(screen.getByRole('button', { name: '删除' }))
    await screen.findByRole('alertdialog')
    await user.click(screen.getByRole('button', { name: '取消' }))
    expect(mDelete).not.toHaveBeenCalled()
  })

  it('删除失败报出原因', async () => {
    const user = userEvent.setup()
    mDelete.mockRejectedValue(new ApiError('DELETE', 500, '服务忙'))
    renderRow(rule())
    await user.click(screen.getByRole('button', { name: '删除' }))
    await user.click(await screen.findByRole('button', { name: '确认删除' }))
    await waitFor(() => expect(lastToast()?.message).toBe('服务忙'))
    expect(lastToast()?.tone).toBe('error')
  })
})
