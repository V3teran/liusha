import { describe, expect, it, vi, afterEach } from 'vitest'
import { getTrafficDetail, listTraffic, listTrafficContentTypes } from './traffic'

const nativeFetch = globalThis.fetch
afterEach(() => {
  ;(globalThis as any).fetch = nativeFetch
  vi.clearAllMocks()
})

function mockJson(status: number, json: unknown) {
  return vi.fn().mockResolvedValue({
    ok: status >= 200 && status < 300,
    status,
    json: () => Promise.resolve(json),
  })
}

describe('代理流量域 API', () => {
  it('listTraffic 无筛选时只有带前缀的路径', async () => {
    const fn = mockJson(200, { items: [], total: 0 })
    ;(globalThis as any).fetch = fn

    await listTraffic()
    expect(fn).toHaveBeenCalledWith('/api/traffic')
  })

  it('listTraffic 的筛选与分页进查询串', async () => {
    const fn = mockJson(200, { items: [], total: 0 })
    ;(globalThis as any).fetch = fn

    await listTraffic(2, 50, { method: 'post', statusClass: '4' })
    const url = (fn.mock.calls[0] as unknown as string[])[0] as string
    expect(url).toContain('/api/traffic?')
    expect(url).toContain('method=post')
    expect(url).toContain('status_min=400')
    expect(url).toContain('status_max=499')
    expect(url).toContain('page=2')
    expect(url).toContain('size=50')
  })

  it('getTrafficDetail 按编号取单条', async () => {
    const fn = mockJson(200, { id: 3 })
    ;(globalThis as any).fetch = fn

    await getTrafficDetail(3)
    expect(fn).toHaveBeenCalledWith('/api/traffic/3')
  })

  it('content-types 候选解出数组', async () => {
    const fn = mockJson(200, { content_types: ['application/json'] })
    ;(globalThis as any).fetch = fn

    await expect(listTrafficContentTypes()).resolves.toEqual(['application/json'])
    expect(fn).toHaveBeenCalledWith('/api/traffic/content-types')
  })
})
