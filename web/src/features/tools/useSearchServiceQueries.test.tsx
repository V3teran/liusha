import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import {
  createSearchService,
  deleteSearchService,
  diagnoseSearchService,
  getSearchServices,
  reorderSearchServices,
  updateSearchService,
} from '@/api/searchServices'
import type { SearchServiceDraft } from '@/api/searchServices'
import {
  useCreateSearchService,
  useDeleteSearchService,
  useDiagnoseSearchService,
  useReorderSearchServices,
  useSearchServices,
  useUpdateSearchService,
} from './useSearchServiceQueries'

vi.mock('@/api/searchServices', () => ({
  getSearchServices: vi.fn(),
  createSearchService: vi.fn(),
  updateSearchService: vi.fn(),
  deleteSearchService: vi.fn(),
  reorderSearchServices: vi.fn(),
  diagnoseSearchService: vi.fn(),
}))
const mocked = {
  get: vi.mocked(getSearchServices),
  create: vi.mocked(createSearchService),
  update: vi.mocked(updateSearchService),
  remove: vi.mocked(deleteSearchService),
  reorder: vi.mocked(reorderSearchServices),
  diagnose: vi.mocked(diagnoseSearchService),
}

const SETUP = { services: [], protocols: [] }
const DRAFT: SearchServiceDraft = { protocol: 'searxng_search', endpoint: 'http://127.0.0.1:8888/search', proxy: '' }

beforeEach(() => {
  vi.clearAllMocks()
  mocked.get.mockResolvedValue(SETUP)
  mocked.create.mockResolvedValue({} as never)
  mocked.update.mockResolvedValue({} as never)
  mocked.diagnose.mockResolvedValue({ ok: true, duration_ms: 10 })
})

// 工具目录的探针：任何搜索服务写入都要连同 ['tools'] 一起失效（检索工具可用性取决于有没有启用的服务）
let toolsFetches = 0
function mount<T>(hook: () => T) {
  toolsFetches = 0
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      {children}
      <ToolsProbe />
    </QueryClientProvider>
  )
  function ToolsProbe() {
    useQuery({ queryKey: ['tools', 'probe'], queryFn: () => Promise.resolve(++toolsFetches) })
    return null
  }
  return { client, view: renderHook(hook, { wrapper }) }
}

const listCallCount = () => mocked.get.mock.calls.length
const settle = () => waitFor(() => {})

describe('useSearchServiceQueries 读取', () => {
  it('列表按同一个键取数（与日志页共用口径的写法不一致时这里兜住）', async () => {
    const { view } = mount(() => useSearchServices())
    await waitFor(() => expect(view.result.current.isSuccess).toBe(true))
    expect(mocked.get).toHaveBeenCalledTimes(1)
  })
})

describe('useSearchServiceQueries 写入后一并刷新', () => {
  it('新建成功后刷新搜索服务列表与工具目录', async () => {
    const { view } = mount(() => ({ services: useSearchServices(), mutate: useCreateSearchService() }))
    await settle()
    expect(listCallCount()).toBe(1)
    expect(toolsFetches).toBe(1)

    view.result.current.mutate.mutate(DRAFT)
    await waitFor(() => expect(view.result.current.mutate.isSuccess).toBe(true))
    await waitFor(() => expect(listCallCount()).toBeGreaterThanOrEqual(2))
    await waitFor(() => expect(toolsFetches).toBeGreaterThanOrEqual(2))
    expect(mocked.create).toHaveBeenCalledWith(DRAFT)
  })

  it('更新成功后刷新列表与工具目录，草稿原样交给服务端', async () => {
    const { view } = mount(() => ({ services: useSearchServices(), mutate: useUpdateSearchService() }))
    await settle()
    expect(toolsFetches).toBe(1)

    view.result.current.mutate.mutate({ id: 'w1', draft: { ...DRAFT, enabled: false } })
    await waitFor(() => expect(mocked.update).toHaveBeenCalledWith('w1', { ...DRAFT, enabled: false }))
    await waitFor(() => expect(listCallCount()).toBeGreaterThanOrEqual(2))
    await waitFor(() => expect(toolsFetches).toBeGreaterThanOrEqual(2))
  })

  it('删除成功后刷新列表与工具目录', async () => {
    const { view } = mount(() => ({ services: useSearchServices(), mutate: useDeleteSearchService() }))
    await settle()

    view.result.current.mutate.mutate('w1')
    await waitFor(() => expect(mocked.remove).toHaveBeenCalledWith('w1'))
    await waitFor(() => expect(listCallCount()).toBeGreaterThanOrEqual(2))
    await waitFor(() => expect(toolsFetches).toBeGreaterThanOrEqual(2))
  })

  it('重排成功后刷新列表与工具目录，整体新顺序原样上送', async () => {
    const { view } = mount(() => ({ services: useSearchServices(), mutate: useReorderSearchServices() }))
    await settle()

    view.result.current.mutate.mutate(['w2', 'w1', 'c1'])
    await waitFor(() => expect(mocked.reorder).toHaveBeenCalledWith(['w2', 'w1', 'c1']))
    await waitFor(() => expect(listCallCount()).toBeGreaterThanOrEqual(2))
    await waitFor(() => expect(toolsFetches).toBeGreaterThanOrEqual(2))
  })

  it('诊断只是测试不落库：不刷新列表与工具目录', async () => {
    const { view } = mount(() => ({ services: useSearchServices(), mutate: useDiagnoseSearchService() }))
    await settle()

    view.result.current.mutate.mutate({ ...DRAFT, id: 'w1' })
    await waitFor(() => expect(view.result.current.mutate.isSuccess).toBe(true))
    expect(mocked.diagnose).toHaveBeenCalledWith({ ...DRAFT, id: 'w1' })
    await settle()
    expect(listCallCount()).toBe(1)
    expect(toolsFetches).toBe(1)
    expect(view.result.current.mutate.data).toEqual({ ok: true, duration_ms: 10 })
  })
})
