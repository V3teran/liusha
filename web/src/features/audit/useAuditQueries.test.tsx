import { renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { listAuditEvents } from '@/api/audit'
import { useAuditList } from './useAuditQueries'

vi.mock('@/api/audit', () => ({ listAuditEvents: vi.fn() }))

const mList = vi.mocked(listAuditEvents)

function wrapper(children: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}

describe('useAuditList 审计列表查询', () => {
  beforeEach(() => {
    mList.mockReset()
  })

  it('按搜索词、筛选与分页取数，筛选原样带出', async () => {
    mList.mockResolvedValue({ items: [], total: 0, page: 1, size: 50, actions: [] })
    const { result } = renderHook(
      () => useAuditList({ query: 'admin', page: 2, size: 50, action: 'task.create', start: '', end: '' }),
      { wrapper: (p) => wrapper(p.children) },
    )
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(mList).toHaveBeenCalledWith('admin', 2, 50, { action: 'task.create', start: '', end: '' })
    expect(result.current.data?.actions).toEqual([])
  })

  it('翻页即新查询：query key 带页码与筛选', async () => {
    mList.mockResolvedValue({ items: [], total: 0, page: 1, size: 50, actions: [] })
    const { result, rerender } = renderHook(
      (p: { page: number; action: string }) => useAuditList({ query: '', page: p.page, size: 50, action: p.action, start: '', end: '' }),
      {
        initialProps: { page: 1, action: '' },
        wrapper: (c) => wrapper(c.children),
      },
    )
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    rerender({ page: 2, action: 'auth.login' })
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(mList).toHaveBeenLastCalledWith('', 2, 50, { action: 'auth.login', start: '', end: '' })
  })

  it('取数失败时错误随查询暴露', async () => {
    mList.mockRejectedValue(new Error('服务返回 500'))
    const { result } = renderHook(() => useAuditList({ query: '', page: 1, size: 50, action: '', start: '', end: '' }), {
      wrapper: (p) => wrapper(p.children),
    })
    await waitFor(() => expect(result.current.isError).toBe(true))
    expect(result.current.error).toBeTruthy()
  })
})
