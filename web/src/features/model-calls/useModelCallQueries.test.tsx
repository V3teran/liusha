import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { describe, expect, it, vi, beforeEach } from 'vitest'
import {
  getModelCallDetail,
  getModelCallFacets,
  getModelCallStat,
  listModelCalls,
} from '@/api/modelCalls'
import type { ModelCallFilters } from '@/api/types'
import { useModelCallDetail, useModelCallFacets, useModelCallSearch, useModelCallStat } from './useModelCallQueries'

vi.mock('@/api/modelCalls', () => ({
  listModelCalls: vi.fn(),
  getModelCallStat: vi.fn(),
  getModelCallFacets: vi.fn(),
  getModelCallDetail: vi.fn(),
}))
const mocked = {
  list: vi.mocked(listModelCalls),
  stat: vi.mocked(getModelCallStat),
  facets: vi.mocked(getModelCallFacets),
  detail: vi.mocked(getModelCallDetail),
}

const FILTERS: ModelCallFilters = { role: '', model: '', onlyErr: false, start: '', end: '' }

// client 在 wrapper 外建一次：rerender 时 wrapper 函数会重跑，client 建在里面每次都是新的缓存，
// 「键不含分页所以不重取」就测不出来了。
function makeWrapper() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return function Wrapper({ children }: { children: ReactNode }) {
    return <QueryClientProvider client={client}>{children}</QueryClientProvider>
  }
}

const item = (id: number) => ({
  id,
  agent_run_id: null,
  task_id: null,
  conversation_id: null,
  assignment_id: null,
  provider: 'openai',
  model: 'gpt-5',
  in_tokens: 1,
  out_tokens: 2,
  cached_tokens: 0,
  latency_ms: 10,
  finish_reason: 'stop',
  error_message: '',
  error_kind: '',
  role: 'planner',
  created_at: '2026-01-01T00:00:00Z',
})

beforeEach(() => {
  vi.clearAllMocks()
  mocked.list.mockResolvedValue({ total: 1, page: 1, size: 50, items: [item(1)] })
  mocked.stat.mockResolvedValue({ calls: 1, in_tokens: 1, out_tokens: 2, cached_tokens: 0, latency_ms: 10 })
  mocked.facets.mockResolvedValue({ roles: ['planner'], models: ['gpt-5'] })
  mocked.detail.mockResolvedValue({ ...item(5), messages: [], result: null })
})

describe('useModelCallQueries', () => {
  it('列表按搜索词、筛选与分页取数', async () => {
    const { result } = renderHook(
      (p: Parameters<typeof useModelCallSearch>[0]) => useModelCallSearch(p),
      { wrapper: makeWrapper(), initialProps: { search: '超时', page: 2, size: 50, ...FILTERS, role: 'planner' } },
    )
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(mocked.list).toHaveBeenCalledWith('超时', 2, 50, { role: 'planner', model: '', onlyErr: false, start: '', end: '' })
    expect(result.current.data?.items[0].id).toBe(1)
  })

  it('翻页是新的查询：列表重取；统计与筛选选项键不含分页，翻页不重新请求', async () => {
    // 与 ModelCallsPage 同一口径传参：stat / facets 只吃 search + filters，page 只进 list
    const props = { search: '', filters: FILTERS, page: 1, size: 50 }
    const { rerender } = renderHook((p: typeof props) => ({
      list: useModelCallSearch({ search: p.search, page: p.page, size: p.size, ...p.filters }),
      stat: useModelCallStat({ search: p.search, ...p.filters }),
      facets: useModelCallFacets({ search: p.search, ...p.filters }),
    }), { wrapper: makeWrapper(), initialProps: props })

    await waitFor(() => expect(mocked.list).toHaveBeenCalledTimes(1))
    expect(mocked.stat).toHaveBeenCalledTimes(1)
    expect(mocked.facets).toHaveBeenCalledTimes(1)

    // 翻页 + 换一份新的筛选对象（内容相同）：list 是新的查询，stat / facets 的键结构不变，不重取
    rerender({ ...props, filters: { ...FILTERS }, page: 2 })
    await waitFor(() => expect(mocked.list).toHaveBeenCalledTimes(2))
    expect(mocked.stat).toHaveBeenCalledTimes(1)
    expect(mocked.facets).toHaveBeenCalledTimes(1)
  })

  it('详情按需拉取：id 为空不发请求', () => {
    const { result } = renderHook(() => useModelCallDetail(null), { wrapper: makeWrapper() })
    expect(result.current.fetchStatus).toBe('idle')
    expect(mocked.detail).not.toHaveBeenCalled()
  })

  it('详情按需拉取：给了 id 才发请求并返回原文', async () => {
    const { result } = renderHook(() => useModelCallDetail(5), { wrapper: makeWrapper() })
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(mocked.detail).toHaveBeenCalledWith(5)
    expect(result.current.data?.id).toBe(5)
  })
})
