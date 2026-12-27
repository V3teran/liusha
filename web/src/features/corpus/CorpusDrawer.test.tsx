import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import { deleteCorpusEntry, getCorpusEntry, updateCorpusEntry, type CorpusDetail, type CorpusEntry } from '@/api/corpus'
import { listScenarios } from '@/api/config'
import { CorpusDrawer } from './CorpusDrawer'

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

const mDetail = getCorpusEntry as unknown as ReturnType<typeof vi.fn>
const mUpdate = updateCorpusEntry as unknown as ReturnType<typeof vi.fn>
const mDelete = deleteCorpusEntry as unknown as ReturnType<typeof vi.fn>
const mScenarios = listScenarios as unknown as ReturnType<typeof vi.fn>

function entry(over: Partial<CorpusEntry> = {}): CorpusEntry {
  return {
    id: 'e1',
    code: 'K7',
    title: '显眼位置的 flag 串先当诱饵再验证',
    content: '带 fake 字样的串多半是诱饵。',
    scenario: { code: 'ctf', name: 'CTF', deleted: false },
    source: 'agent',
    indexed: true,
    confirmations: 2,
    adoptions: { succeeded: 3, failed: 1 },
    created_at: '2026-11-20T10:00:00Z',
    updated_at: '2026-11-20T11:00:00Z',
    ...over,
  }
}

const adoption = {
  task_id: 't2',
  task_goal: '另一道题',
  task_status: 'completed' as const,
  action_id: 'a1',
  action_status: 'completed',
  instruction: '先验证诱饵再提交',
  citations: [
    { code: 'K2', adopted_at: '2026-11-20T11:00:00Z', snapshot: { title: '早期版本', content: '按自然年度统计。', source: 'expert' as const, updated_at: '2026-10-15T10:00:01Z' } },
    { code: 'K5', adopted_at: '2026-11-20T11:01:00Z', snapshot: null },
  ],
  outcome: 'succeeded' as const,
  adopted_at: '2026-11-20T11:00:00Z',
  settled_at: '2026-11-20T11:30:00Z',
}

const detail = (over: Partial<CorpusDetail> = {}): CorpusDetail => ({
  entry: entry(),
  confirmations: [{ task_id: 't1', task_goal: '解 CTF 题', confirmed_at: '2026-11-20T11:00:00Z' }],
  adoptions: [],
  ...over,
})

function renderDrawer(props: Partial<Parameters<typeof CorpusDrawer>[0]> = {}) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const merged = {
    id: 'e1',
    placeholder: null as CorpusEntry | null,
    semantic: false,
    onClose: vi.fn(),
    ...props,
  }
  const rendered = render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <CorpusDrawer {...merged} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return { ...merged, unmount: rendered.unmount }
}

const drawer = () => screen.getByRole('dialog')

beforeEach(() => {
  vi.clearAllMocks()
  mScenarios.mockResolvedValue([
    { code: 'ctf', name: 'CTF', description: '', body: '', enabled: true, is_builtin: true, is_default: false, customized: [], shadows_builtin: false },
  ])
})

describe('CorpusDrawer 知识详情', () => {
  it('id 为空时抽屉关闭，不渲染内容', () => {
    renderDrawer({ id: '' })
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('详情还没取回时先用列表行撑住：编号、标题、来源、范围都在', () => {
    mDetail.mockReturnValue(new Promise(() => {}))
    renderDrawer({ placeholder: entry() })
    const dialog = drawer()
    expect(within(dialog).getByText('K7')).toBeTruthy()
    expect(within(dialog).getByText('显眼位置的 flag 串先当诱饵再验证')).toBeTruthy()
    expect(within(dialog).getByText('任务沉淀')).toBeTruthy()
    expect(within(dialog).getByText('CTF')).toBeTruthy()
  })

  it('详情取回后展示正文、印证任务与跳转、时间', async () => {
    mDetail.mockResolvedValue(detail())
    renderDrawer()
    const dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByText('带 fake 字样的串多半是诱饵。')).toBeTruthy()
    expect(within(dialog).getByText('解 CTF 题')).toBeTruthy()
    const jump = within(dialog).getByRole('link', { name: '任务' })
    expect(jump.getAttribute('href')).toBe('/tasks?task=t1&selected=t1')
    expect(within(dialog).getByText('创建')).toBeTruthy()
    expect(within(dialog).getAllByText(/2026-/).length).toBeGreaterThanOrEqual(2)
    // semantic=false：不标注待建索引
    expect(within(dialog).queryByText('待建索引')).toBeNull()
  })

  it('语义检索启用而条目还没建索引时标注「待建索引」', async () => {
    mDetail.mockResolvedValue(detail({ entry: entry({ indexed: false }) }))
    renderDrawer({ semantic: true })
    const dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByText('待建索引')).toBeTruthy()
  })

  it('引用动作：结局文案与跳转、原始引用可展开', async () => {
    mDetail.mockResolvedValue(detail({ adoptions: [adoption] }))
    renderDrawer()
    const dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByRole('heading', { name: '引用动作 1' })).toBeTruthy()
    const item = within(dialog).getByText('先验证诱饵再提交').closest('li')!
    expect(within(item).getByText('有产出')).toBeTruthy()
    expect(within(item).getByRole('link', { name: '任务' }).getAttribute('href')).toBe('/tasks?task=t2&selected=t2')
    expect(within(item).getByText(/落定于/)).toBeTruthy()
    await userEvent.click(within(item).getByText('查看原始引用（2）'))
    expect(within(item).getByText('K2 · 早期版本')).toBeVisible()
    expect(within(item).getByText('K5 · 引用版本不明')).toBeVisible()
  })

  it('没有印证时按来源说话：人工编写说还没印证，任务沉淀说任务已删', async () => {
    mDetail.mockResolvedValue(detail({ confirmations: [], entry: entry({ source: 'expert' }) }))
    const first = renderDrawer()
    const dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByText('尚无任务印证这条人工编写的知识。')).toBeTruthy()
    first.unmount()
    mDetail.mockResolvedValue(detail({ confirmations: [] }))
    renderDrawer()
    const dialog2 = await screen.findByRole('dialog')
    expect(await within(dialog2).findByText('沉淀它的任务已被删除。')).toBeTruthy()
  })

  it('详情加载失败：给可重试的错误，不落成空白', async () => {
    mDetail.mockRejectedValue(new ApiError('GET', 404, '条目不存在'))
    renderDrawer()
    const dialog = await screen.findByRole('dialog')
    expect(await within(dialog).findByText('条目不存在')).toBeTruthy()
    expect(within(dialog).getByRole('button', { name: '重试' })).toBeTruthy()
  })
})

describe('CorpusDrawer 编辑', () => {
  it('编辑态：没有改动时保存禁用，改动后只提交改了的字段，成功即退出编辑', async () => {
    const user = userEvent.setup()
    mDetail.mockResolvedValue(detail())
    mUpdate.mockResolvedValue(entry({ source: 'expert' }))
    renderDrawer()
    const dialog = await screen.findByRole('dialog')
    await user.click(await within(dialog).findByRole('button', { name: '编辑' }))
    const save = within(dialog).getByRole('button', { name: '保存' })
    expect(save).toBeDisabled()
    await user.type(within(dialog).getByLabelText('标题'), '改')
    expect(within(dialog).getByText('保存后成为人工编写，任务收尾不再改写它')).toBeTruthy()
    expect(save).toBeEnabled()
    await user.click(save)
    await waitFor(() => expect(mUpdate).toHaveBeenCalledWith('e1', { title: '显眼位置的 flag 串先当诱饵再验证改' }))
    await within(dialog).findByRole('button', { name: '编辑' })
  })

  it('人工编写的条目改正文没有「成为人工编写」的提示', async () => {
    const user = userEvent.setup()
    mDetail.mockResolvedValue(detail({ entry: entry({ source: 'expert' }) }))
    renderDrawer()
    const dialog = await screen.findByRole('dialog')
    await user.click(await within(dialog).findByRole('button', { name: '编辑' }))
    await user.type(within(dialog).getByLabelText('正文'), '补')
    expect(within(dialog).queryByText('保存后成为人工编写，任务收尾不再改写它')).toBeNull()
    expect(within(dialog).getByRole('button', { name: '保存' })).toBeEnabled()
  })

  it('删除需确认：确认后调用删除并关闭抽屉', async () => {
    const user = userEvent.setup()
    mDetail.mockResolvedValue(detail())
    mDelete.mockResolvedValue(undefined)
    const props = renderDrawer()
    const dialog = await screen.findByRole('dialog')
    await user.click(await within(dialog).findByRole('button', { name: '删除' }))
    expect(mDelete).not.toHaveBeenCalled()
    const confirm = screen.getByRole('alertdialog', { name: '删除知识' })
    expect(within(confirm).getByText(/删除后不可恢复/)).toBeTruthy()
    await user.click(within(confirm).getByRole('button', { name: '确认删除' }))
    await waitFor(() => expect(mDelete).toHaveBeenCalledWith('e1'))
    await waitFor(() => expect(props.onClose).toHaveBeenCalled())
  })
})
