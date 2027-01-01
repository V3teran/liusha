import type { ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { findingKeys, useFindingDetail, useFindingList } from './useFindingQueries'
import { getFinding, listFindings } from '@/api/findings'
import type { FindingListResponse, FindingRow } from '@/api/types'

vi.mock('@/api/findings', () => ({
  listFindings: vi.fn(),
  getFinding: vi.fn(),
}))

const PAGE = (findings: FindingRow[], total: number): FindingListResponse => ({ findings, total, page: 1, size: 50 })

const mockList = vi.mocked(listFindings)
const mockDetail = vi.mocked(getFinding)

const FINDING: FindingRow = {
  id: 'f-1',
  seq: 1,
  severity: 'high',
  summary: 'SQL 注入漏洞',
  host: 'example.com',
  class: 'sqli',
  class_name: 'SQL 注入',
  cwe: 'CWE-89',
  source: 'proxy',
  status: 'open',
  created_at: '2026-06-01T00:00:00Z',
}

function wrapper() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>
}

describe('useFindingQueries 发现台账数据层', () => {
  it('列表带着筛选与翻页去取，查询键把三者都算进去', async () => {
    mockList.mockResolvedValue(PAGE([FINDING], 1))
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const { result } = renderHook(() => useFindingList({ severity: 'high', search: '注入' }, 2, 50), {
      wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
    })
    await waitFor(() => expect(result.current.data?.total).toBe(1))
    expect(mockList).toHaveBeenCalledWith({ severity: 'high', search: '注入', page: 2, size: 50 })
    expect(client.getQueryCache().getAll().map((q) => q.queryKey)).toContainEqual(
      findingKeys.list({ severity: 'high', search: '注入' }, 2, 50),
    )
  })

  it('筛选或翻页变化时旧数据先留屏（keepPreviousData），新数据到了再换', async () => {
    let resolveB: (v: FindingListResponse) => void = () => {}
    mockList.mockImplementation((filters) => {
      if (filters?.severity === 'low') {
        return new Promise((resolve) => {
          resolveB = resolve
        })
      }
      return Promise.resolve(PAGE([FINDING], 1))
    })
    const { result, rerender } = renderHook(({ severity }: { severity: string }) => useFindingList({ severity }, 1, 50), {
      initialProps: { severity: 'high' },
      wrapper: wrapper(),
    })
    await waitFor(() => expect(result.current.data?.total).toBe(1))

    rerender({ severity: 'low' })
    // 低危那一页还在路上：高危的旧数据照常显示，表格不闪空
    await waitFor(() => expect(result.current.isPlaceholderData).toBe(true))
    expect(result.current.data?.total).toBe(1)

    resolveB(PAGE([], 0))
    await waitFor(() => expect(result.current.data?.total).toBe(0))
    expect(result.current.isPlaceholderData).toBe(false)
  })

  it('详情按 id 取；id 为空时根本不发请求', async () => {
    const { result: empty, rerender: rerenderEmpty } = renderHook(({ id }: { id: string }) => useFindingDetail(id), {
      initialProps: { id: '' },
      wrapper: wrapper(),
    })
    expect(mockDetail).not.toHaveBeenCalled()
    expect(empty.current.fetchStatus).toBe('idle')

    mockDetail.mockResolvedValueOnce(FINDING)
    rerenderEmpty({ id: 'f-1' })
    await waitFor(() => expect(empty.current.data).toEqual(FINDING))
    expect(mockDetail).toHaveBeenCalledWith('f-1')
  })
})
