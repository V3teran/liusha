import { act, renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import {
  createCorpusEntry,
  deleteCorpusEntry,
  getCorpusEntry,
  listCorpus,
  searchCorpus,
  type CorpusEntry,
} from '@/api/corpus'
import {
  corpusKeys,
  useCorpusDetail,
  useCorpusFilters,
  useCorpusList,
  useCorpusRetrievalParams,
  useCorpusSearch,
  useCreateCorpusEntry,
  useDeleteCorpusEntry,
} from './useCorpusQueries'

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

const mList = listCorpus as unknown as ReturnType<typeof vi.fn>
const mSearch = searchCorpus as unknown as ReturnType<typeof vi.fn>
const mDetail = getCorpusEntry as unknown as ReturnType<typeof vi.fn>
const mCreate = createCorpusEntry as unknown as ReturnType<typeof vi.fn>
const mDelete = deleteCorpusEntry as unknown as ReturnType<typeof vi.fn>

function makeWrapper() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <QueryClientProvider client={qc}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  )
  return { qc, wrapper }
}

function entry(id: string): CorpusEntry {
  return {
    id,
    code: 'K1',
    title: '标题',
    content: '正文',
    scenario: null,
    source: 'agent',
    indexed: true,
    confirmations: 0,
    adoptions: { succeeded: 0, failed: 0 },
    created_at: '2026-11-20T10:00:00Z',
    updated_at: '2026-11-20T11:00:00Z',
  }
}

beforeEach(() => {
  vi.clearAllMocks()
})

describe('useCorpusFilters URL 筛选', () => {
  it('从 URL 读筛选：general=true 时 scenario 清空，sort 只认 failed', () => {
    const { result } = renderHook(
      () => useCorpusFilters(),
      {
        wrapper: ({ children }) => (
          <MemoryRouter initialEntries={['/corpus?search=诱饵&general=true&scenario=ctf&sort=failed']}>
            <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>
          </MemoryRouter>
        ),
      },
    )
    expect(result.current.filters).toEqual({ search: '诱饵', scenario: '', general: true, source: '', sort: 'failed' })
  })

  it('sort 不是 failed 时按最近更新，general 未开时保留场景', () => {
    const { result } = renderHook(() => useCorpusFilters(), {
      wrapper: ({ children }) => (
        <MemoryRouter initialEntries={['/corpus?scenario=ctf&sort=weird']}>
          <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>
        </MemoryRouter>
      ),
    })
    expect(result.current.filters).toEqual({ search: '', scenario: 'ctf', general: false, source: '', sort: 'updated' })
  })

  it('setFilters 写回 URL：general 时清掉场景、非 failed 的排序删参、页码一并回到第一页', async () => {
    const { result } = renderHook(() => useCorpusFilters(), {
      wrapper: ({ children }) => (
        <MemoryRouter initialEntries={['/corpus?page=3&scenario=ctf&sort=failed']}>
          <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>
        </MemoryRouter>
      ),
    })
    await act(async () => result.current.setFilters({ search: '诱饵', scenario: 'ctf', general: true, source: 'agent', sort: 'updated' }))
    expect(result.current.filters).toEqual({ search: '诱饵', scenario: '', general: true, source: 'agent', sort: 'updated' })
    expect(result.current.page).toBe(1)
  })

  it('resetFilters 清空全部筛选', async () => {
    const { result } = renderHook(() => useCorpusFilters(), {
      wrapper: ({ children }) => (
        <MemoryRouter initialEntries={['/corpus?search=x&general=true&page=2']}>
          <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>
        </MemoryRouter>
      ),
    })
    await act(async () => result.current.resetFilters())
    expect(result.current.filters).toEqual({ search: '', scenario: '', general: false, source: '', sort: 'updated' })
    expect(result.current.page).toBe(1)
  })
})

describe('useCorpusList / useCorpusSearch / useCorpusDetail 请求时机', () => {
  it('列表按筛选、页码与每页条数请求', async () => {
    mList.mockResolvedValue({ items: [], total: 0 })
    const filters = { search: '', scenario: 'ctf', general: false, source: '', sort: 'updated' as const }
    renderHook(() => useCorpusList(filters, 2, 50), { wrapper: makeWrapper().wrapper })
    await waitFor(() => expect(mList).toHaveBeenCalledWith(filters, 2, 50))
  })

  it('检索：query 为空不发请求', async () => {
    renderHook(() => useCorpusSearch('', 'ctf'), { wrapper: makeWrapper().wrapper })
    await act(async () => new Promise((r) => setTimeout(r, 10)))
    expect(mSearch).not.toHaveBeenCalled()
  })

  it('检索：query 非空按视角（场景）请求', async () => {
    mSearch.mockResolvedValue({ mode: 'lexical', fallback: '', threshold: 0.05, hits: [] })
    renderHook(() => useCorpusSearch('诱饵', 'ctf'), { wrapper: makeWrapper().wrapper })
    await waitFor(() => expect(mSearch).toHaveBeenCalledWith('诱饵', 'ctf'))
  })

  it('详情：id 为空不请求，有 id 才请求', async () => {
    mDetail.mockResolvedValue({ entry: entry('e1'), confirmations: [], adoptions: [] })
    const { rerender } = renderHook(({ id }: { id: string }) => useCorpusDetail(id), {
      initialProps: { id: '' },
      wrapper: makeWrapper().wrapper,
    })
    await act(async () => new Promise((r) => setTimeout(r, 10)))
    expect(mDetail).not.toHaveBeenCalled()
    rerender({ id: 'e1' })
    await waitFor(() => expect(mDetail).toHaveBeenCalledWith('e1'))
  })
})

describe('useCorpusRetrievalParams 检索参数', () => {
  it('从 URL 读查询与视角，submit 写回', async () => {
    const { result } = renderHook(() => useCorpusRetrievalParams(), {
      wrapper: ({ children }) => (
        <MemoryRouter initialEntries={['/corpus?q=诱饵&as=ctf']}>
          <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>
        </MemoryRouter>
      ),
    })
    expect(result.current.query).toBe('诱饵')
    expect(result.current.scenario).toBe('ctf')
    await act(async () => result.current.submit('新查询', ''))
    expect(result.current.query).toBe('新查询')
    expect(result.current.scenario).toBe('')
  })
})

describe('写入后的缓存失效', () => {
  it('新建成功后失效整个 corpus 前缀（列表、详情都在内）', async () => {
    const { qc, wrapper } = makeWrapper()
    const listKey = corpusKeys.list({ search: '', scenario: '', general: false, source: '', sort: 'updated' }, 1, 50)
    const detailKey = corpusKeys.detail('e1')
    qc.setQueryData(listKey, { items: [], total: 0 })
    qc.setQueryData(detailKey, { entry: entry('e1'), confirmations: [], adoptions: [] })
    mCreate.mockResolvedValue(entry('e2'))
    const { result } = renderHook(() => useCreateCorpusEntry(), { wrapper })
    await act(async () => result.current.mutate({ title: '标题', content: '正文', scenario: null }))
    await waitFor(() => {
      expect(qc.getQueryState(listKey)?.isInvalidated).toBe(true)
      expect(qc.getQueryState(detailKey)?.isInvalidated).toBe(true)
    })
  })

  it('删除成功后失效其余 corpus 查询，唯独被删条目的详情不重取', async () => {
    const { qc, wrapper } = makeWrapper()
    const listKey = corpusKeys.list({ search: '', scenario: '', general: false, source: '', sort: 'updated' }, 1, 50)
    const goneKey = corpusKeys.detail('gone')
    const otherKey = corpusKeys.detail('kept')
    qc.setQueryData(listKey, { items: [], total: 0 })
    qc.setQueryData(goneKey, { entry: entry('gone'), confirmations: [], adoptions: [] })
    qc.setQueryData(otherKey, { entry: entry('kept'), confirmations: [], adoptions: [] })
    mDelete.mockResolvedValue(undefined)
    const { result } = renderHook(() => useDeleteCorpusEntry(), { wrapper })
    await act(async () => result.current.mutate('gone'))
    await waitFor(() => {
      expect(qc.getQueryState(listKey)?.isInvalidated).toBe(true)
      expect(qc.getQueryState(otherKey)?.isInvalidated).toBe(true)
    })
    // 详情抽屉此刻还开着：重取只会拿到 404
    expect(qc.getQueryState(goneKey)?.isInvalidated).toBe(false)
    expect(qc.getQueryData(goneKey)).toBeTruthy()
  })
})
