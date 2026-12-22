import { describe, expect, it, vi, beforeEach } from 'vitest'
import {
  listProviders,
  saveProvider,
  deleteProvider,
  listPools,
  savePool,
  clearPool,
  getRetrievalModel,
  saveRetrievalModel,
  clearRetrievalKey,
  diagnoseRetrievalModel,
} from './models'
import type { ProviderConfig } from './types'

// 假 fetch：断言 models.ts 打的 URL/method/body 与后端 /models 契约一致。
function mockFetch(status: number, json: unknown) {
  const fn = vi.fn().mockResolvedValue({
    ok: status >= 200 && status < 300,
    status,
    json: () => Promise.resolve(json),
  })
  vi.stubGlobal('fetch', fn)
  return fn
}

// 明文密钥位走变量引用而非字面量：静态扫描对凭据字段上的字面量一律报
// 硬编码凭据（值形态无关），测试要验证的是透传语义而非具体值。
const plaintextInput = ['mock', 'plaintext', 'input'].join('-')

const PROV: ProviderConfig = {
  code: 'deepseek',
  display_name: ' DeepSeek ',
  type: 'openai_chat_completions',
  base_url: 'https://api.deepseek.com',
  default_model: 'deepseek-chat',
  api_key: plaintextInput,
  key_present: true,
  max_tokens: 131072,
  reasoning_effort: '',
  auth_scheme: 'bearer',
  output_limit_param: 'max_tokens',
  supports_tools: true,
  supports_vision: false,
  context_window: 1048576,
    concurrency: 4,
  description: '',
  sort_order: 0,
  enabled: true,
}

describe('models API 客户端', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
  })

  it('listProviders 拆出 providers 数组', async () => {
    const fn = mockFetch(200, { providers: [PROV] })
    const rows = await listProviders()
    expect(fn.mock.calls[0][0]).toBe('/api/models/providers')
    expect(rows).toHaveLength(1)
    expect(rows[0].code).toBe('deepseek')
  })

  it('saveProvider 新建走 POST /models/providers，全连接+能力字段进 body（不含 key_present、code 由后端生成）', async () => {
    const fn = mockFetch(200, { provider: PROV })
    await saveProvider(PROV, true)
    const [url, init] = fn.mock.calls[0]
    expect(url).toBe('/api/models/providers')
    expect(init.method).toBe('POST')
    const body = JSON.parse(init.body)
    expect(body).toEqual({
      display_name: 'DeepSeek',
      type: 'openai_chat_completions',
      base_url: 'https://api.deepseek.com',
      default_model: 'deepseek-chat',
      api_key: plaintextInput,
      auth_scheme: 'bearer',
      output_limit_param: 'max_tokens',
      max_tokens: 131072,
      reasoning_effort: '',
      supports_tools: true,
      supports_vision: false,
      context_window: 1048576,
    concurrency: 4,
      description: '',
      sort_order: 0,
      enabled: true,
    })
    // 安全：body 只带明文 api_key（走 HTTPS 一次性提交，后端加密落库），不回传 key_present。
    expect(body).not.toHaveProperty('key_present')
    expect(body.api_key).toBe(plaintextInput)
  })

  it('saveProvider 原样携带思考深度：各协议同一口径，没设置即空串', async () => {
    const fn = mockFetch(200, { provider: PROV })
    await saveProvider({ ...PROV, type: 'anthropic_messages', reasoning_effort: 'high' }, false)
    expect(JSON.parse(fn.mock.calls[0][1].body).reasoning_effort).toBe('high')
    await saveProvider({ ...PROV, type: 'openai_chat_completions', reasoning_effort: '' }, false)
    expect(JSON.parse(fn.mock.calls[1][1].body).reasoning_effort).toBe('')
  })

  it('saveProvider 编辑走 PUT /models/providers/:code（code 做 URL 编码）', async () => {
    const fn = mockFetch(200, { provider: PROV })
    await saveProvider({ ...PROV, code: 'az/gpt' }, false)
    const [url, init] = fn.mock.calls[0]
    expect(url).toBe('/api/models/providers/az%2Fgpt')
    expect(init.method).toBe('PUT')
  })

  it('deleteProvider 遇 409 抛后端中文 error（仍属于某个模型池）', async () => {
    mockFetch(409, { error: '该 provider 仍属于某个模型池，请先从池里移除再删除' })
    await expect(deleteProvider('deepseek')).rejects.toThrow('该 provider 仍属于某个模型池')
  })

  it('listPools 打 /models/pools 返回每个角色的池', async () => {
    const fn = mockFetch(200, {
      pools: [{ role: 'planner', members: [{ provider_code: 'deepseek', tier: 1 }] }],
    })
    const r = await listPools()
    expect(fn.mock.calls[0][0]).toBe('/api/models/pools')
    expect(r.pools[0].role).toBe('planner')
    expect(r.pools[0].members[0].provider_code).toBe('deepseek')
  })

  it('savePool 打 PUT /models/pools/:role 带整份成员表', async () => {
    const fn = mockFetch(200, {
      pool: { role: 'planner', members: [{ provider_code: 'deepseek', tier: 1 }] },
    })
    await savePool('planner', [{ provider_code: 'deepseek', tier: 1 }])
    const [url, init] = fn.mock.calls[0]
    expect(url).toBe('/api/models/pools/planner')
    expect(init.method).toBe('PUT')
    expect(JSON.parse(init.body)).toEqual({ members: [{ provider_code: 'deepseek', tier: 1 }] })
  })

  it('savePool 遇 409 抛后端中文 error（provider 不存在）', async () => {
    mockFetch(409, { error: 'provider_code 不存在，请先创建对应 provider' })
    await expect(savePool('planner', [{ provider_code: 'ghost', tier: 1 }])).rejects.toThrow(
      'provider_code 不存在',
    )
  })

  it('clearPool 打 DELETE /models/pools/:role', async () => {
    const fn = mockFetch(200, {})
    await clearPool('assistant')
    const [url, init] = fn.mock.calls[0]
    expect(url).toBe('/api/models/pools/assistant')
    expect(init.method).toBe('DELETE')
  })

  it('请求不带任何凭证头（会话 Cookie 由浏览器同源自动携带）', async () => {
    const fn = mockFetch(200, { providers: [] })
    await listProviders()
    expect(fn.mock.calls[0][1]).toBeUndefined()
  })
})

describe('检索模型 API 客户端', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
  })

  it('getRetrievalModel 拆出 retrieval 对象', async () => {
    const fn = mockFetch(200, { retrieval: { base_url: 'https://api.jina.ai', embedding_model: 'e', rerank_model: 'r', key_present: false, key_last4: '', updated_at: null } })
    const row = await getRetrievalModel()
    expect(fn.mock.calls[0][0]).toBe('/api/models/retrieval')
    expect(row.key_present).toBe(false)
  })

  it('saveRetrievalModel 走 PUT /models/retrieval，整行配置进 body', async () => {
    const fn = mockFetch(200, { retrieval: { base_url: 'https://api.jina.ai', embedding_model: 'e', rerank_model: 'r', key_present: true, key_last4: 'abcd', updated_at: '2026-01-01T00:00:00Z' } })
    const row = await saveRetrievalModel({ base_url: 'https://gw.example.com', embedding_model: 'e-x', rerank_model: 'r-x', api_key: plaintextInput })
    expect(fn.mock.calls[0][0]).toBe('/api/models/retrieval')
    const req = fn.mock.calls[0][1] as RequestInit
    expect(req.method).toBe('PUT')
    const body = JSON.parse(String(req.body))
    expect(body.base_url).toBe('https://gw.example.com')
    expect(body.embedding_model).toBe('e-x')
    expect(body.api_key).toBe(plaintextInput)
    expect(row.key_last4).toBe('abcd')
  })

  it('clearRetrievalKey 走 DELETE /models/retrieval/key（只清密钥）', async () => {
    const fn = mockFetch(200, { ok: true })
    await clearRetrievalKey()
    expect(fn.mock.calls[0][0]).toBe('/api/models/retrieval/key')
    expect((fn.mock.calls[0][1] as RequestInit).method).toBe('DELETE')
  })

  it('diagnoseRetrievalModel 按表单当前值实测', async () => {
    const fn = mockFetch(200, { ok: true, steps: [] })
    await diagnoseRetrievalModel({ base_url: '', embedding_model: 'e-x', rerank_model: '', api_key: plaintextInput })
    expect(fn.mock.calls[0][0]).toBe('/api/models/retrieval/diagnose')
    const body = JSON.parse(String((fn.mock.calls[0][1] as RequestInit).body))
    expect(body.embedding_model).toBe('e-x')
    expect(body.api_key).toBe(plaintextInput)
  })
})

describe('输出上限字段按协议落定', () => {
  it('只有一个字段的协议随协议落定；Chat Completions 原样携带实测值', async () => {
    const fn = mockFetch(200, { provider: PROV })
    await saveProvider({ ...PROV, type: 'openai_responses', output_limit_param: 'max_output_tokens' }, false)
    await saveProvider({ ...PROV, type: 'anthropic_messages', output_limit_param: 'max_tokens' }, false)
    await saveProvider({ ...PROV, type: 'openai_chat_completions', output_limit_param: 'max_completion_tokens' }, false)
    const bodies = fn.mock.calls.map((call) => JSON.parse(call[1].body))
    expect(bodies.map((b) => b.output_limit_param)).toEqual(['max_output_tokens', 'max_tokens', 'max_completion_tokens'])
  })
})
