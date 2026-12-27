import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { importCorpus, previewCorpusImport } from '@/api/corpus'
import { listScenarios } from '@/api/config'
import { CorpusImportDialog } from './CorpusImportDialog'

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

const mPreview = previewCorpusImport as unknown as ReturnType<typeof vi.fn>
const mImport = importCorpus as unknown as ReturnType<typeof vi.fn>
const mScenarios = listScenarios as unknown as ReturnType<typeof vi.fn>

function mdFile(name: string, text: string) {
  return new File([text], name, { type: 'text/markdown' })
}

function renderDialog(over: Partial<Parameters<typeof CorpusImportDialog>[0]> = {}) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const props = {
    open: true,
    onOpenChange: vi.fn(),
    onImported: vi.fn(),
    ...over,
  }
  render(
    <QueryClientProvider client={qc}>
      <CorpusImportDialog {...props} />
    </QueryClientProvider>,
  )
  return props
}

beforeEach(() => {
  vi.clearAllMocks()
  mScenarios.mockResolvedValue([
    { code: 'ctf', name: 'CTF', description: '', body: '', enabled: true, is_builtin: true, is_default: false, customized: [], shadows_builtin: false },
  ])
})

describe('CorpusImportDialog 导入 Markdown', () => {
  it('未选文件时预览按钮禁用，没有切分结果区', async () => {
    renderDialog()
    const dialog = await screen.findByRole('dialog', { name: '导入 Markdown' })
    expect(within(dialog).getByRole('button', { name: '预览' })).toBeDisabled()
    expect(within(dialog).queryByRole('region', { name: '切分结果' })).toBeNull()
  })

  it('一次最多 20 个文件：超出时提示且不可提交', async () => {
    const user = userEvent.setup()
    renderDialog()
    const dialog = await screen.findByRole('dialog', { name: '导入 Markdown' })
    const files = Array.from({ length: 21 }, (_, i) => mdFile(`f${i}.md`, '# 甲\n一'))
    await user.upload(within(dialog).getByLabelText('文件'), files)
    expect(within(dialog).getByRole('alert')).toHaveTextContent('一次最多导入 20 个文件')
    expect(within(dialog).getByRole('button', { name: '预览' })).toBeDisabled()
    expect(mPreview).not.toHaveBeenCalled()
  })

  it('预览切分结果：重复的条目标「跳过」，提交按钮只数非重复', async () => {
    const user = userEvent.setup()
    mPreview.mockResolvedValue([
      { file: 'a.md', title: '甲', content: '一', duplicate: false },
      { file: 'a.md', title: '乙', content: '二', duplicate: true },
    ])
    renderDialog()
    const dialog = await screen.findByRole('dialog', { name: '导入 Markdown' })
    const file = mdFile('a.md', '# 甲\n一\n# 乙\n二')
    await user.upload(within(dialog).getByLabelText('文件'), file)
    await user.click(within(dialog).getByRole('button', { name: '预览' }))
    expect(await within(dialog).findByRole('region', { name: '切分结果' })).toBeTruthy()
    expect(within(dialog).getByText('切出 2 条，其中 1 条与已有正文相同、导入时跳过')).toBeTruthy()
    expect(within(dialog).getByText('跳过')).toBeTruthy()
    const submit = within(dialog).getByRole('button', { name: '导入 1 条' })
    expect(submit).toBeEnabled()
    expect(mPreview).toHaveBeenCalledWith([file])
  })

  it('全部重复时没有可导入的条目，提交按钮禁用', async () => {
    const user = userEvent.setup()
    mPreview.mockResolvedValue([{ file: 'a.md', title: '甲', content: '一', duplicate: true }])
    renderDialog()
    const dialog = await screen.findByRole('dialog', { name: '导入 Markdown' })
    await user.upload(within(dialog).getByLabelText('文件'), mdFile('a.md', '# 甲\n一'))
    await user.click(within(dialog).getByRole('button', { name: '预览' }))
    await within(dialog).findByRole('region', { name: '切分结果' })
    expect(within(dialog).getByRole('button', { name: '导入 0 条' })).toBeDisabled()
    expect(mImport).not.toHaveBeenCalled()
  })

  it('多个文件时每条预览带来源文件名', async () => {
    const user = userEvent.setup()
    mPreview.mockResolvedValue([
      { file: 'a.md', title: '甲', content: '一', duplicate: false },
      { file: 'b.md', title: '乙', content: '二', duplicate: false },
    ])
    renderDialog()
    const dialog = await screen.findByRole('dialog', { name: '导入 Markdown' })
    await user.upload(within(dialog).getByLabelText('文件'), [mdFile('a.md', '# 甲\n一'), mdFile('b.md', '# 乙\n二')])
    await user.click(within(dialog).getByRole('button', { name: '预览' }))
    await within(dialog).findByRole('region', { name: '切分结果' })
    expect(within(dialog).getByText('a.md · 一')).toBeTruthy()
    expect(within(dialog).getByText('b.md · 二')).toBeTruthy()
  })

  it('确认导入带上所选场景，成功后回执并关闭；关闭即清掉预览', async () => {
    const user = userEvent.setup()
    mPreview.mockResolvedValue([{ file: 'a.md', title: '甲', content: '一', duplicate: false }])
    mImport.mockResolvedValue({ imported: 1, duplicates: 0 })
    const props = renderDialog()
    const dialog = await screen.findByRole('dialog', { name: '导入 Markdown' })
    await within(dialog).findByRole('option', { name: 'CTF' })
    await user.selectOptions(within(dialog).getByLabelText('适用范围'), 'ctf')
    await user.upload(within(dialog).getByLabelText('文件'), mdFile('a.md', '# 甲\n一'))
    await user.click(within(dialog).getByRole('button', { name: '预览' }))
    await user.click(await within(dialog).findByRole('button', { name: '导入 1 条' }))
    await waitFor(() => expect(mImport).toHaveBeenCalledWith([expect.any(File)], 'ctf'))
    await waitFor(() => {
      expect(props.onImported).toHaveBeenCalledWith({ imported: 1, duplicates: 0 })
      expect(props.onOpenChange).toHaveBeenCalledWith(false)
    })
  })

  it('换了文件预览作废，回到选文件那一步', async () => {
    const user = userEvent.setup()
    mPreview.mockResolvedValue([{ file: 'a.md', title: '甲', content: '一', duplicate: false }])
    renderDialog()
    const dialog = await screen.findByRole('dialog', { name: '导入 Markdown' })
    await user.upload(within(dialog).getByLabelText('文件'), mdFile('a.md', '# 甲\n一'))
    await user.click(within(dialog).getByRole('button', { name: '预览' }))
    await within(dialog).findByRole('region', { name: '切分结果' })
    await user.upload(within(dialog).getByLabelText('文件'), mdFile('b.md', '# 乙\n二'))
    await waitFor(() => expect(within(dialog).queryByRole('region', { name: '切分结果' })).toBeNull())
    expect(within(dialog).getByRole('button', { name: '预览' })).toBeEnabled()
    expect(mImport).not.toHaveBeenCalled()
  })

  it('关闭后重开：文件、场景与预览都清空', async () => {
    const user = userEvent.setup()
    mPreview.mockResolvedValue([{ file: 'a.md', title: '甲', content: '一', duplicate: false }])
    const props = renderDialog()
    const dialog = await screen.findByRole('dialog', { name: '导入 Markdown' })
    await user.upload(within(dialog).getByLabelText('文件'), mdFile('a.md', '# 甲\n一'))
    await user.click(within(dialog).getByRole('button', { name: '预览' }))
    await within(dialog).findByRole('region', { name: '切分结果' })
    await user.click(within(dialog).getByRole('button', { name: '取消' }))
    await waitFor(() => expect(props.onOpenChange).toHaveBeenCalledWith(false))
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <CorpusImportDialog {...props} onOpenChange={vi.fn()} />
      </QueryClientProvider>,
    )
    const reopened = await screen.findByRole('dialog', { name: '导入 Markdown' })
    expect((within(reopened).getByLabelText('文件') as HTMLInputElement).value).toBe('')
    expect(within(reopened).getByRole('button', { name: '预览' })).toBeDisabled()
  })
})
