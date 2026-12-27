import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { proxyKeys, useProxyStatus } from './useProxyStatus'
import { getProxyStatus } from '@/api/proxy'
import type { ProxyStatus } from '@/api/types'

vi.mock('@/api/proxy', () => ({ getProxyStatus: vi.fn() }))
const mockStatus = vi.mocked(getProxyStatus)

const STATUS: ProxyStatus = {
  state: 'online',
  last_seen_at: '2026-06-10T08:00:00Z',
  started_at: '2026-06-10T07:00:00Z',
  last_request_at: '2026-06-10T07:30:00Z',
  public_addr: ':58588',
  ca_fingerprint: 'AB:CD:EF',
}

describe('useProxyStatus 代理运行状态', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    mockStatus.mockReset()
    mockStatus.mockResolvedValue(STATUS)
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  // 假定时器下 waitFor 自己的定时器也走不进：用推进 0ms 把挂载后的首取冲出来
  const settle = () => vi.advanceTimersByTimeAsync(0)

  function mount() {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    let data: ProxyStatus | undefined
    function Probe() {
      data = useProxyStatus().data
      return null
    }
    render(
      <QueryClientProvider client={client}>
        <Probe />
      </QueryClientProvider>,
    )
    return { client, data: () => data }
  }

  it('取一次状态交回调用方，查询键与代理流量页共用同一份缓存', async () => {
    const { client, data } = mount()
    await settle()
    await settle()
    expect(data()).toBe(STATUS)
    expect(client.getQueryCache().getAll().map((q) => q.queryKey)).toContainEqual(proxyKeys.status())
  })

  it('代理每 10 秒心跳一次，状态查询每 15 秒跟着刷新', async () => {
    mount()
    await settle()
    await settle()
    expect(mockStatus).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(15_000)
    expect(mockStatus).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(15_000)
    expect(mockStatus).toHaveBeenCalledTimes(3)
  })
})
