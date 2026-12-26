import { describe, expect, it, vi, afterEach } from 'vitest'
import { getVersion } from './version'
import { PROXY_CA_URL, getProxyStatus } from './proxy'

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

describe('版本与代理接入域 API', () => {
  it('getVersion GET /version', async () => {
    const fn = mockJson(200, { version: 'v0.23.0' })
    ;(globalThis as any).fetch = fn

    await expect(getVersion()).resolves.toEqual({ version: 'v0.23.0' })
    expect(fn).toHaveBeenCalledWith('/api/version')
  })

  it('getProxyStatus GET /proxy', async () => {
    const fn = mockJson(200, { listen: '127.0.0.1:8588' })
    ;(globalThis as any).fetch = fn

    await expect(getProxyStatus()).resolves.toEqual({ listen: '127.0.0.1:8588' })
    expect(fn).toHaveBeenCalledWith('/api/proxy')
  })

  it('根证书地址拼在 /api 前缀下', () => {
    expect(PROXY_CA_URL).toBe('/api/proxy/ca.crt')
  })
})
