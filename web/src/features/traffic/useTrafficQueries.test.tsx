import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getTrafficDetail, listTraffic, listTrafficContentTypes } from '@/api/traffic'
import type { TrafficFilters } from '@/api/types'
import { useTrafficContentTypes, useTrafficDetail, useTrafficList } from './useTrafficQueries'

vi.mock('@/api/traffic', () => ({
  listTraffic: vi.fn(),
  getTrafficDetail: vi.fn(),
  listTrafficContentTypes: vi.fn(),
}))
const mocked = {
  list: vi.mocked(listTraffic),
  detail: vi.mocked(getTrafficDetail),
  contentTypes: vi.mocked(listTrafficContentTypes),
}

const FILTERS: TrafficFilters = { method: 'GET', contentType: '', statusClass: '2', search: '', since: '', until: '' }

function makeWrapper() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return function Wrapper({ children }: { children: ReactNode }) {
    return <QueryClientProvider client={client}>{children}</QueryClientProvider>
  }
}

const summary = (id: number) => ({
  id,
  host: 'api.example.com',
  method: 'GET',
  path: '/v1/x',
  url: `https://api.example.com/v1/x?id=${id}`,
  content_type: 'application/json',
  status_code: 200,
  resp_len: 64,
  captured_at: '2026-01-01T00:00:00Z',
})

beforeEach(() => {
  vi.clearAllMocks()
  mocked.list.mockResolvedValue({ items: [summary(1)], total: 1, page: 1, size: 50 })
  mocked.detail.mockResolvedValue({ ...summary(7), request_raw: 'GET / HTTP/1.1\r\n', response_raw: 'HTTP/1.1 200 OK\r\n', request_body_truncated_at: 0, response_body_truncated_at: 0, consumed_by: [] })
  mocked.contentTypes.mockResolvedValue(['application/json', 'text/html'])
})

describe('useTrafficQueries', () => {
  it('列表按筛选、页码与每页条数取数', async () => {
    const { result } = renderHook(() => useTrafficList(FILTERS, 3, 100), { wrapper: makeWrapper() })
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(mocked.list).toHaveBeenCalledWith(3, 100, FILTERS)
    expect(result.current.data?.items[0].id).toBe(1)
  })

  it('content-type 候选独立取数（全表 distinct，不随筛选变化）', async () => {
    const { result } = renderHook(() => useTrafficContentTypes(), { wrapper: makeWrapper() })
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(mocked.contentTypes).toHaveBeenCalledTimes(1)
    expect(result.current.data).toEqual(['application/json', 'text/html'])
  })

  it('详情按需拉取：id 为空不发请求', () => {
    const { result } = renderHook(() => useTrafficDetail(null), { wrapper: makeWrapper() })
    expect(result.current.fetchStatus).toBe('idle')
    expect(mocked.detail).not.toHaveBeenCalled()
  })

  it('详情按需拉取：给了 id 才发请求并返回原文', async () => {
    const { result } = renderHook(() => useTrafficDetail(7), { wrapper: makeWrapper() })
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(mocked.detail).toHaveBeenCalledWith(7)
    expect(result.current.data?.request_raw).toContain('GET / HTTP/1.1')
  })
})
