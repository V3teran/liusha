import { describe, expect, it, vi, afterEach } from 'vitest'
import { getOverview, getOverviewHealth, viewerTimeZone } from './overview'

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

describe('概览域 API', () => {
  it('viewerTimeZone 回退 UTC', () => {
    const tz = viewerTimeZone()
    expect(typeof tz).toBe('string')
    expect(tz.length).toBeGreaterThan(0)
  })

  it('getOverview 带时区与天数窗口（转义时区名）', async () => {
    const fn = mockJson(200, { days: [] })
    ;(globalThis as any).fetch = fn

    await getOverview('Asia/Shanghai', 14)
    expect(fn).toHaveBeenCalledWith(
      `/api/overview?tz=${encodeURIComponent('Asia/Shanghai')}&days=14`,
    )
  })

  it('getOverviewHealth GET health 子路径', async () => {
    const fn = mockJson(200, { runners: [] })
    ;(globalThis as any).fetch = fn

    await getOverviewHealth()
    expect(fn).toHaveBeenCalledWith('/api/overview/health')
  })
})
