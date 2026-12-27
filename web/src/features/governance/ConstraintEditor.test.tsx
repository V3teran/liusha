import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { StandingConstraint } from '@/api/governance'
import { createConstraint, updateConstraint } from '@/api/governance'
import { ApiError } from '@/api/client'
import { useToastStore } from '@/components/ui/toast'
import { ConstraintEditor } from './ConstraintEditor'

// 只替换保存接口；字数上限与脏标记的口径照组件真身测
vi.mock('@/api/governance', async (importOriginal) => ({ ...(await importOriginal<typeof import('@/api/governance')>()), createConstraint: vi.fn(), updateConstraint: vi.fn() }))
const mCreate = createConstraint as unknown as ReturnType<typeof vi.fn>
const mUpdate = updateConstraint as unknown as ReturnType<typeof vi.fn>

const constraint = (over: Partial<StandingConstraint> = {}): StandingConstraint => ({
  id: 'c1',
  code: 'C1',
  body: '不得删除或修改目标上的业务数据',
  enabled: true,
  created_at: '',
  updated_at: '',
  ...over,
})

function renderEditor(c: StandingConstraint | null) {
  const props = { constraint: c, onCancel: vi.fn(), onSaved: vi.fn(), onDirtyChange: vi.fn() }
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <ConstraintEditor {...props} />
    </QueryClientProvider>,
  )
  return props
}

const bodyBox = () => screen.getByRole('textbox', { name: /新的通用约束|编辑 C1/ })
const lastToast = () => useToastStore.getState().items.at(-1)

describe('通用约束的行内编辑器', () => {
  beforeEach(() => {
    mCreate.mockReset().mockResolvedValue(constraint({ id: 'c2' }))
    mUpdate.mockReset().mockResolvedValue(constraint())
  })

  it('新建：标题写新的通用约束，正文为空时不能保存', () => {
    renderEditor(null)
    expect(screen.getByRole('textbox', { name: '新的通用约束' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '保存' })).toBeDisabled()
  })

  it('新建提交的是去空白后的正文，成功报已添加并收起', async () => {
    const user = userEvent.setup()
    const { onSaved } = renderEditor(null)
    await user.type(bodyBox(), '不碰生产环境  ')
    await user.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(mCreate).toHaveBeenCalledWith('不碰生产环境', true))
    expect(mUpdate).not.toHaveBeenCalled()
    expect(lastToast()?.message).toBe('通用约束已添加')
    expect(onSaved).toHaveBeenCalledTimes(1)
  })

  it('编辑已有约束：保持启用状态提交更新，成功报编号', async () => {
    const user = userEvent.setup()
    const { onSaved } = renderEditor(constraint({ enabled: true }))
    await user.clear(bodyBox())
    await user.type(bodyBox(), '改后的约束')
    await user.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(mUpdate).toHaveBeenCalledWith('c1', '改后的约束', true))
    expect(mCreate).not.toHaveBeenCalled()
    expect(lastToast()?.message).toBe('C1 已保存')
    expect(onSaved).toHaveBeenCalledTimes(1)
  })

  it('脏标记按提交时的写法比：只加空白不算改过', async () => {
    const user = userEvent.setup()
    const { onDirtyChange } = renderEditor(constraint())
    expect(onDirtyChange).toHaveBeenCalledWith(false)
    await user.type(bodyBox(), '   ')
    expect(onDirtyChange).toHaveBeenLastCalledWith(false)

    await user.type(bodyBox(), '再补一句')
    expect(onDirtyChange).toHaveBeenLastCalledWith(true)
  })

  it('取消直接报给调用方（有改动要不要确认由调用方管）', async () => {
    const user = userEvent.setup()
    const { onCancel } = renderEditor(constraint())
    await user.click(screen.getByRole('button', { name: '取消' }))
    expect(onCancel).toHaveBeenCalledTimes(1)
  })

  it('字数照正文实际字数计，上限 500', async () => {
    const user = userEvent.setup()
    renderEditor(null)
    expect(screen.getByText('0 / 500')).toBeInTheDocument()
    await user.type(bodyBox(), '约束 ab')
    expect(screen.getByText('5 / 500')).toBeInTheDocument()
    expect(bodyBox().getAttribute('maxlength')).toBe('500')
  })

  it('保存失败在编辑器里就地报出原因', async () => {
    const user = userEvent.setup()
    mCreate.mockRejectedValue(new ApiError('POST', 409, '存在重复的约束'))
    renderEditor(null)
    await user.type(bodyBox(), '重复的约束')
    await user.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('存在重复的约束'))
    expect(mCreate).toHaveBeenCalledTimes(1)
  })
})
