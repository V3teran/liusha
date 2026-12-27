import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { createCorpusEntry } from '@/api/corpus'
import { listScenarios } from '@/api/config'
import { CorpusCreateDialog } from './CorpusCreateDialog'

vi.mock('@/api/corpus', () => ({
  listCorpus: vi.fn(),
  getCorpusFacets: vi.fn(),
  getCorpusStatus: vi.fn(),
  getCorpusEntry: vi.fn(),
  createCorpusEntry: vi.fn(),
  updateCorpusEntry: vi.fn(),
  deleteCorpusEntry: vi.fn(),
  searchCorpus: vi.fn(),
  importCorpus: vi.fn(),
  previewCorpusImport: vi.fn(),
}))

vi.mock('@/api/config', () => ({ listScenarios: vi.fn() }))

const mCreate = createCorpusEntry as unknown as ReturnType<typeof vi.fn>
const mScenarios = listScenarios as unknown as ReturnType<typeof vi.fn>

function renderDialog(over: Partial<Parameters<typeof CorpusCreateDialog>[0]> = {}) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const props = {
    open: true,
    onOpenChange: vi.fn(),
    onOpenEntry: vi.fn(),
    ...over,
  }
  render(
    <QueryClientProvider client={qc}>
      <CorpusCreateDialog {...props} />
    </QueryClientProvider>,
  )
  return props
}

async function fillDraft(user: ReturnType<typeof userEvent.setup>, scenario = false) {
  const dialog = await screen.findByRole('dialog', { name: '录入知识' })
  if (scenario) {
    await within(dialog).findByRole('option', { name: 'CTF' })
    await user.selectOptions(within(dialog).getByLabelText('适用范围'), 'ctf')
  }
  await user.type(within(dialog).getByLabelText('标题'), '标题')
  await user.type(within(dialog).getByLabelText('正文'), '正文')
  return dialog
}

beforeEach(() => {
  vi.clearAllMocks()
  mScenarios.mockResolvedValue([
    { code: 'ctf', name: 'CTF', description: '', body: '', enabled: true, is_builtin: true, is_default: false, customized: [], shadows_builtin: false },
  ])
})

describe('CorpusCreateDialog 录入知识', () => {
  it('标题与正文齐全才可提交；空草稿时录入按钮禁用', async () => {
    const user = userEvent.setup()
    renderDialog()
    const dialog = await screen.findByRole('dialog', { name: '录入知识' })
    const submit = within(dialog).getByRole('button', { name: '录入' })
    expect(submit).toBeDisabled()
    await user.type(within(dialog).getByLabelText('标题'), '标题')
    expect(submit).toBeDisabled()
    await user.type(within(dialog).getByLabelText('正文'), '正文')
    expect(submit).toBeEnabled()
  })

  it('提交带上所选场景；成功后关闭并打开新条目', async () => {
    const user = userEvent.setup()
    mCreate.mockResolvedValue({
      id: 'e9', code: 'K9', title: '标题', content: '正文', scenario: null, source: 'expert',
      indexed: false, confirmations: 0, adoptions: { succeeded: 0, failed: 0 }, created_at: '', updated_at: '',
    })
    const props = renderDialog()
    await fillDraft(user, true)
    await user.click(within(screen.getByRole('dialog', { name: '录入知识' })).getByRole('button', { name: '录入' }))
    await waitFor(() => expect(mCreate).toHaveBeenCalledWith({ title: '标题', content: '正文', scenario: 'ctf' }))
    await waitFor(() => {
      expect(props.onOpenEntry).toHaveBeenCalledWith('e9')
      expect(props.onOpenChange).toHaveBeenCalledWith(false)
    })
  })

  it('正文与已有条目重复（409 带出 ID）：给出查看入口，点击关闭并打开已有条目', async () => {
    const user = userEvent.setup()
    mCreate.mockRejectedValue(new ApiError('POST', 409, '已有正文相同的知识条目', { existing_id: 'e1' }))
    const props = renderDialog()
    const dialog = await fillDraft(user)
    await user.click(within(dialog).getByRole('button', { name: '录入' }))
    expect(await within(dialog).findByText(/已有正文相同的知识条目/)).toBeTruthy()
    const view = within(dialog).getByRole('button', { name: '查看已有条目' })
    await user.click(view)
    await waitFor(() => {
      expect(props.onOpenEntry).toHaveBeenCalledWith('e1')
      expect(props.onOpenChange).toHaveBeenCalledWith(false)
    })
  })

  it('409 但错误体没带已有条目 ID 时不给查看入口', async () => {
    const user = userEvent.setup()
    mCreate.mockRejectedValue(new ApiError('POST', 409, '重复', {}))
    renderDialog()
    const dialog = await fillDraft(user)
    await user.click(within(dialog).getByRole('button', { name: '录入' }))
    expect(await within(dialog).findByText(/重复/)).toBeTruthy()
    expect(within(dialog).queryByRole('button', { name: '查看已有条目' })).toBeNull()
  })

  it('录入成功关闭后重开：草稿已清空，从头填写', async () => {
    const user = userEvent.setup()
    mCreate.mockResolvedValue({
      id: 'e9', code: 'K9', title: '标题', content: '正文', scenario: null, source: 'expert',
      indexed: false, confirmations: 0, adoptions: { succeeded: 0, failed: 0 }, created_at: '', updated_at: '',
    })
    const props = renderDialog()
    const dialog = await fillDraft(user)
    await user.click(within(dialog).getByRole('button', { name: '录入' }))
    await waitFor(() => expect(props.onOpenChange).toHaveBeenCalledWith(false))
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <CorpusCreateDialog {...props} onOpenChange={vi.fn()} />
      </QueryClientProvider>,
    )
    const reopened = await screen.findByRole('dialog', { name: '录入知识' })
    await waitFor(() => {
      expect(within(reopened).getByLabelText('标题')).toHaveValue('')
      expect(within(reopened).getByLabelText('正文')).toHaveValue('')
    })
    expect(within(reopened).getByRole('button', { name: '录入' })).toBeDisabled()
  })
})
