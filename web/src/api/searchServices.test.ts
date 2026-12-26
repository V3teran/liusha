import { describe, expect, it, vi, afterEach } from 'vitest'
import {
  createSearchService,
  deleteSearchService,
  diagnoseSearchService,
  getSearchServices,
  reorderSearchServices,
  updateSearchService,
} from './searchServices'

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

describe('搜索服务域 API', () => {
  it('getSearchServices GET 配置', async () => {
    const fn = mockJson(200, { services: [] })
    ;(globalThis as any).fetch = fn

    await getSearchServices()
    expect(fn).toHaveBeenCalledWith('/api/search-services')
  })

  it('新建 POST、更新 PUT、删除 DELETE', async () => {
    const fn = mockJson(200, {})
    ;(globalThis as any).fetch = fn
    const draft = { protocol: 'searxng', endpoint: 'http://127.0.0.1:8080', proxy: '' } as never

    await createSearchService(draft)
    expect(fn).toHaveBeenCalledWith('/api/search-services', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(draft),
    })

    await updateSearchService('sv1', draft)
    expect(fn).toHaveBeenCalledWith('/api/search-services/sv1', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(draft),
    })

    await deleteSearchService('sv1')
    expect(fn).toHaveBeenCalledWith('/api/search-services/sv1', { method: 'DELETE' })
  })

  it('排序 PUT 新顺序', async () => {
    const fn = mockJson(200, {})
    ;(globalThis as any).fetch = fn

    await reorderSearchServices(['b', 'a'])
    expect(fn).toHaveBeenCalledWith('/api/search-services/order', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ ids: ['b', 'a'] }),
    })
  })

  it('诊断 POST 到 diagnose', async () => {
    const fn = mockJson(200, { ok: true })
    ;(globalThis as any).fetch = fn
    const draft = { protocol: 'searxng', endpoint: 'http://x', proxy: '' } as never
    await diagnoseSearchService(draft)
    expect(fn).toHaveBeenCalledWith('/api/search-services/diagnose', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(draft),
    })
  })
})
