import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { deleteSchedule, listSchedules, setScheduleEnabled } from '@/api/schedules'
import { SCHEDULES_KEY, useDeleteSchedule, useSchedules, useToggleSchedule } from './useScheduleQueries'

vi.mock('@/api/schedules', () => ({
  listSchedules: vi.fn(),
  setScheduleEnabled: vi.fn(),
  deleteSchedule: vi.fn(),
}))

const wrapper = (children: ReactNode) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}

describe('useScheduleQueries 定时模板', () => {
  beforeEach(() => {
    vi.mocked(listSchedules).mockReset()
    vi.mocked(setScheduleEnabled).mockReset()
    vi.mocked(deleteSchedule).mockReset()
  })

  it('抽屉没开（enabled=false）不取列表', async () => {
    const { result } = renderHook(() => useSchedules(false), { wrapper: (p) => wrapper(p.children) })
    await waitFor(() => expect(result.current.fetchStatus).toBe('idle'))
    expect(vi.mocked(listSchedules)).not.toHaveBeenCalled()
  })

  it('启停成功后失效列表（下次触发时间以服务端为准，前端不自行推算）', async () => {
    vi.mocked(setScheduleEnabled).mockResolvedValue(undefined as never)
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(SCHEDULES_KEY, [{ id: 's1' }])
    const { result } = renderHook(() => useToggleSchedule(), {
      wrapper: (p) => <QueryClientProvider client={client}>{p.children}</QueryClientProvider>,
    })
    await act(async () => {
      await result.current.mutateAsync({ id: 's1', enabled: false })
    })
    expect(vi.mocked(setScheduleEnabled)).toHaveBeenCalledWith('s1', false)
    expect(client.getQueryState(SCHEDULES_KEY)?.isInvalidated).toBe(true)
  })

  it('删除成功后同样失效列表', async () => {
    vi.mocked(deleteSchedule).mockResolvedValue(undefined as never)
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(SCHEDULES_KEY, [{ id: 's2' }])
    const { result } = renderHook(() => useDeleteSchedule(), {
      wrapper: (p) => <QueryClientProvider client={client}>{p.children}</QueryClientProvider>,
    })
    await act(async () => {
      await result.current.mutateAsync('s2')
    })
    expect(vi.mocked(deleteSchedule)).toHaveBeenCalledWith('s2')
    expect(client.getQueryState(SCHEDULES_KEY)?.isInvalidated).toBe(true)
  })
})
