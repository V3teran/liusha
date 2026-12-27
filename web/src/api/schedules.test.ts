import { describe, expect, it, vi, afterEach } from 'vitest'
import { deleteSchedule, listSchedules, setScheduleEnabled } from './schedules'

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

describe('定时模板域 API', () => {
  it('listSchedules 解出 items', async () => {
    const fn = mockJson(200, { items: [{ id: 's1', title: '夜间复扫', enabled: true }] })
    ;(globalThis as any).fetch = fn

    await expect(listSchedules()).resolves.toHaveLength(1)
    expect(fn).toHaveBeenCalledWith('/api/schedules')
  })

  it('setScheduleEnabled PATCH，返回写后的模板', async () => {
    const fn = mockJson(200, { schedule: { id: 's1', enabled: false } })
    ;(globalThis as any).fetch = fn

    await expect(setScheduleEnabled('s1', false)).resolves.toEqual({ id: 's1', enabled: false })
    expect(fn).toHaveBeenCalledWith('/api/schedules/s1', {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ enabled: false }),
    })
  })

  it('setScheduleEnabled 的编号经 encodeURIComponent', async () => {
    ;(globalThis as any).fetch = mockJson(200, { schedule: {} })
    await setScheduleEnabled('a/b', true)
    expect((globalThis as any).fetch).toHaveBeenCalledWith(
      '/api/schedules/a%2Fb',
      expect.anything(),
    )
  })

  it('deleteSchedule DELETE', async () => {
    const fn = mockJson(200, { deleted: true })
    ;(globalThis as any).fetch = fn

    await deleteSchedule('s2')
    expect(fn).toHaveBeenCalledWith('/api/schedules/s2', { method: 'DELETE' })
  })
})
