import { describe, expect, it, vi, afterEach } from 'vitest'
import { listAuditEvents } from './audit'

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

describe('审计域 API', () => {
  it('缺省参数只有路径（无查询串）', async () => {
    const fn = mockJson(200, { items: [], total: 0 })
    ;(globalThis as any).fetch = fn

    await listAuditEvents('', 1, 0)
    expect(fn).toHaveBeenCalledWith('/api/audit?')
  })

  it('操作者去空白后才作为参数', async () => {
    const fn = mockJson(200, { items: [], total: 0 })
    ;(globalThis as any).fetch = fn

    await listAuditEvents('  admin  ', 1, 0)
    expect(fn).toHaveBeenCalledWith('/api/audit?actor=admin')
  })

  it('页码与页大小只在前沿时发送', async () => {
    const fn = mockJson(200, { items: [], total: 0 })
    ;(globalThis as any).fetch = fn

    await listAuditEvents('', 2, 50)
    const url = (fn.mock.calls[0] as unknown as string[])[0] as string
    expect(url).toContain('page=2')
    expect(url).toContain('size=50')
  })

  it('时间窗换算成 ISO（datetime-local 原值不作参数）', async () => {
    const fn = mockJson(200, { items: [], total: 0 })
    ;(globalThis as any).fetch = fn

    await listAuditEvents('', 1, 0, { start: '2026-01-02T10:00', end: '2026-01-03T23:59' })
    const url = (fn.mock.calls[0] as unknown as string[])[0] as string
    expect(url).toContain(encodeURIComponent(new Date('2026-01-02T10:00').toISOString()))
    expect(url).not.toContain('2026-01-02T10%3A00&end=2026') // 原值不作参数
  })

  it('非法时间不进参数', async () => {
    const fn = mockJson(200, { items: [], total: 0 })
    ;(globalThis as any).fetch = fn

    await listAuditEvents('', 1, 0, { start: '不是时间' })
    const url = (fn.mock.calls[0] as unknown as string[])[0] as string
    expect(url).not.toContain('start')
  })

  it('动作词表筛选', async () => {
    const fn = mockJson(200, { items: [], total: 0 })
    ;(globalThis as any).fetch = fn

    await listAuditEvents('', 1, 0, { action: 'task.create' })
    const url = (fn.mock.calls[0] as unknown as string[])[0] as string
    expect(url).toContain('action=task.create')
  })
})
