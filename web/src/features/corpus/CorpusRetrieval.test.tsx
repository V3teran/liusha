import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { searchCorpus, type CorpusEntry, type CorpusSearchResult } from '@/api/corpus'
import { CorpusRetrieval } from './CorpusRetrieval'

vi.mock('@/api/corpus', () => ({
  searchCorpus: vi.fn(),
}))

const mSearch = searchCorpus as unknown as ReturnType<typeof vi.fn>

function hitEntry(over: Partial<CorpusEntry> = {}): CorpusEntry {
  return {
    id: 'e1',
    code: 'K7',
    title: '显眼位置的 flag 串先当诱饵再验证',
    content: '带 fake 字样的串多半是诱饵。',
    scenario: { code: 'ctf', name: 'CTF', deleted: false },
    source: 'agent',
    indexed: true,
    confirmations: 2,
    adoptions: { succeeded: 0, failed: 0 },
    created_at: '2026-11-20T10:00:00Z',
    updated_at: '2026-11-20T11:00:00Z',
    ...over,
  }
}

const result = (over: Partial<CorpusSearchResult> = {}): CorpusSearchResult => ({
  mode: 'lexical',
  fallback: '',
  threshold: 0.05,
  hits: [{ entry: hitEntry(), score: 0.4166 }],
  ...over,
})

function renderRetrieval(initial = '/corpus', over: Partial<Parameters<typeof CorpusRetrieval>[0]> = {}) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const props = {
    selectedId: '',
    onOpenEntry: vi.fn(),
    onHits: vi.fn(),
    ...over,
  }
  render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initial]}>
        <CorpusRetrieval {...props} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return props
}

beforeEach(() => {
  vi.clearAllMocks()
})

describe('CorpusRetrieval 检索测试', () => {
  it('URL 已带查询与视角时打开即检索', async () => {
    mSearch.mockResolvedValue(result())
    renderRetrieval('/corpus?q=诱饵&as=ctf')
    await waitFor(() => expect(mSearch).toHaveBeenCalledWith('诱饵', 'ctf'))
    // 表单同步 URL 里的值
    expect(await screen.findByLabelText('查询')).toHaveValue('诱饵')
  })

  it('提交检索：查询去首尾空白后写出发起，空查询按钮禁用', async () => {
    const user = userEvent.setup()
    mSearch.mockResolvedValue(result())
    renderRetrieval()
    const submit = screen.getByRole('button', { name: '检索' })
    expect(submit).toBeDisabled()
    await user.type(screen.getByLabelText('查询'), '  诱饵  ')
    expect(submit).toBeEnabled()
    await user.click(submit)
    await waitFor(() => expect(mSearch).toHaveBeenCalledWith('诱饵', ''))
  })

  it('语义检索成功：说明行写相关度门槛；结果行可打开条目并回传当前条目', async () => {
    const user = userEvent.setup()
    mSearch.mockResolvedValue(result({ mode: 'semantic', threshold: 0.3 }))
    const props = renderRetrieval()
    await user.type(screen.getByLabelText('查询'), '诱饵')
    await user.click(screen.getByRole('button', { name: '检索' }))
    expect(await screen.findByText('语义检索 · 相关度 ≥ 0.3')).toBeTruthy()
    const row = screen.getByRole('row', { name: '查看知识：显眼位置的 flag 串先当诱饵再验证' })
    expect(within(row).getByText('0.42')).toBeTruthy()
    await user.click(row)
    expect(props.onOpenEntry).toHaveBeenCalledWith('e1')
    await waitFor(() => expect(props.onHits).toHaveBeenCalledWith([hitEntry()]))
  })

  it('语义故障退字面检索：说明行如实写原因', async () => {
    const user = userEvent.setup()
    mSearch.mockResolvedValue(result({ fallback: '重排: timeout' }))
    renderRetrieval()
    await user.type(screen.getByLabelText('查询'), '诱饵')
    await user.click(screen.getByRole('button', { name: '检索' }))
    expect(
      await screen.findByText('字面检索 · 覆盖率 ≥ 0.05 · 语义检索暂不可用：重排: timeout'),
    ).toBeTruthy()
  })

  it('没有相关知识时给出空态与说明', async () => {
    const user = userEvent.setup()
    mSearch.mockResolvedValue(result({ hits: [] }))
    renderRetrieval()
    await user.type(screen.getByLabelText('查询'), '冷门')
    await user.click(screen.getByRole('button', { name: '检索' }))
    expect(await screen.findByText('暂无相关的知识')).toBeTruthy()
    expect(screen.getByText('知识库里没有与这条查询相关的条目，智能体此时会拿到空结果。')).toBeTruthy()
  })

  it('检索失败：给出可重试的错误', async () => {
    const user = userEvent.setup()
    mSearch.mockRejectedValue(new Error('网络断了'))
    renderRetrieval()
    await user.type(screen.getByLabelText('查询'), '诱饵')
    await user.click(screen.getByRole('button', { name: '检索' }))
    expect(await screen.findByText('网络断了')).toBeTruthy()
    expect(screen.getByRole('button', { name: '重试' })).toBeTruthy()
  })
})
