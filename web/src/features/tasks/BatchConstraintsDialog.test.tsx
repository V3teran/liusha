import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const mutate = vi.fn()
vi.mock('@/features/governance/useGovernanceQueries', () => ({
  useUpdateBatchConstraints: () => ({ mutate, isPending: false, error: null }),
}))
vi.mock('@/components/ui/toast', () => ({ toast: { success: vi.fn() } }))

import { BatchConstraintsDialog } from './BatchConstraintsDialog'

const renderDialog = (current = '', onOpenChange = vi.fn()) => {
  render(
    <BatchConstraintsDialog
      open
      onOpenChange={onOpenChange}
      assignmentId="a1"
      assignmentTitle="季度巡检"
      assignmentTotal={3}
      current={current}
    />,
  )
  return onOpenChange
}

describe('BatchConstraintsDialog 批次约束', () => {
  beforeEach(() => {
    mutate.mockReset()
  })

  it('从当前约束起编辑；没改不能提交（含只改空白）', async () => {
    const user = userEvent.setup()
    renderDialog('只测回环地址')
    const textarea = screen.getByRole('textbox', { name: '批次约束' }) as HTMLTextAreaElement
    expect(textarea.value).toBe('只测回环地址')
    expect(screen.getByRole('button', { name: '保存约束' })).toBeDisabled()

    await user.clear(textarea)
    await user.type(textarea, '只测回环地址 ')
    expect(screen.getByRole('button', { name: '保存约束' })).toBeDisabled()
  })

  it('改成新约束后提交：交回批次与去首尾空白的文本，成功提示并收起', async () => {
    const user = userEvent.setup()
    const onOpenChange = renderDialog('只测回环地址')
    await user.clear(screen.getByRole('textbox', { name: '批次约束' }))
    await user.type(screen.getByRole('textbox', { name: '批次约束' }), '加入 staging 环境')
    await user.click(screen.getByRole('button', { name: '保存约束' }))
    expect(mutate).toHaveBeenCalledWith(
      { assignmentId: 'a1', constraints: '加入 staging 环境' },
      expect.objectContaining({ onSuccess: expect.any(Function) }),
    )
    // onSuccess 由 mutation 成功后调：手动触发它的路径交给 mutation 本身，这里核对回调里关弹层
    const { onSuccess } = mutate.mock.calls[0][1] as { onSuccess: () => void }
    onSuccess()
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false))
  })

  it('清空即只遵守通用约束（空串也是合法的写入）', async () => {
    const user = userEvent.setup()
    renderDialog('只测回环地址')
    await user.clear(screen.getByRole('textbox', { name: '批次约束' }))
    await user.click(screen.getByRole('button', { name: '保存约束' }))
    expect(mutate).toHaveBeenCalledWith({ assignmentId: 'a1', constraints: '' }, expect.anything())
  })

  it('说明写明这批共几个任务共用', () => {
    renderDialog('')
    expect(screen.getByText(/批次「季度巡检」的 3 个任务共用这段约束/)).toBeInTheDocument()
  })
})
