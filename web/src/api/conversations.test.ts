import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import {
  listConversations,
  listMessages,
  startConversation,
  followUp,
  deleteConversation,
  renameConversation,
  listAssistantModels,
  setAssistantModel,
} from './conversations'
import { ApiError } from './client'

// fetch 污染治理：每个用例后强制还原原生 fetch（对齐 client.test.ts 的口径）。
const nativeFetch = globalThis.fetch
afterEach(() => {
  ;(globalThis as any).fetch = nativeFetch
})

describe('会话域 API', () => {
  beforeEach(() => {
    ;(globalThis as any).fetch = vi.fn()
  })

  afterEach(() => {
    vi.clearAllMocks()
    ;(globalThis as any).fetch = undefined
  })

  describe('HTTP 请求', () => {
    it('listConversations 返回会话列表 + hasMore，且带 limit/offset query', async () => {
      const mockFetch = vi.fn().mockResolvedValue({
        ok: true,
        json: vi.fn().mockResolvedValue({
          conversations: [{ id: 'c1', title: 'scan1', task_id: 's1', source: 'direct', created_at: '2026-06-10T00:00:00Z', updated_at: '2026-06-10T00:00:00Z' }],
          has_more: true,
        }),
      })
      ;(globalThis as any).fetch = mockFetch

      const result = await listConversations({ limit: 30, offset: 30 })

      expect(mockFetch).toHaveBeenCalledWith(
        expect.stringContaining('/conversations?limit=30&offset=30'),
      )
      expect(result.conversations).toHaveLength(1)
    })

    it('listConversations 传 source 时带 source query（服务端过滤，保证分页边界正确）', async () => {
      const mockFetch = vi.fn().mockResolvedValue({
        ok: true,
        json: vi.fn().mockResolvedValue({ conversations: [], has_more: false }),
      })
      ;(globalThis as any).fetch = mockFetch

      await listConversations({ source: 'proxy' })

      expect(mockFetch).toHaveBeenCalledWith(expect.stringContaining('source=proxy'))
    })

    it('listConversations 带关键词时交给服务端检索', async () => {
      const mockFetch = vi.fn().mockResolvedValue({
        ok: true,
        json: vi.fn().mockResolvedValue({ conversations: [], has_more: false, total: 0 }),
      })
      ;(globalThis as any).fetch = mockFetch

      await listConversations({ search: ' 商城 ' })

      expect(mockFetch).toHaveBeenCalledWith(expect.stringContaining('search=%E5%95%86%E5%9F%8E'))
    })

    it('listMessages 接受 afterSeq 参数', async () => {
      const mockFetch = vi.fn().mockResolvedValue({
        ok: true,
        json: vi.fn().mockResolvedValue({
          messages: [{ seq: 1, role: 'user', kind: 'message', content: 'hi', metadata: null, created_at: '2026-06-10T00:00:00Z' }],
        }),
      })
      ;(globalThis as any).fetch = mockFetch

      await listMessages('c1', 100)

      expect(mockFetch).toHaveBeenCalledWith('/api/conversations/c1/messages?after_seq=100')
    })

    it('startConversation 发送 POST 并返回 conversation_id', async () => {
      const mockFetch = vi.fn().mockResolvedValue({
        ok: true,
        json: vi.fn().mockResolvedValue({ conversation_id: 'conv-123', task_id: 't-456' }),
      })
      ;(globalThis as any).fetch = mockFetch

      const result = await startConversation('scan target')

      expect(result.conversation_id).toBe('conv-123')
      expect(result.task_id).toBe('t-456')
      expect(mockFetch).toHaveBeenCalledWith('/api/conversations', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ brief: 'scan target' }),
      })
    })

    it('startConversation 带上给助手选的模型与思考深度（没另选就不带这两个键）', async () => {
      const mockFetch = vi.fn().mockResolvedValue({
        ok: true,
        json: vi.fn().mockResolvedValue({ conversation_id: 'conv-123', task_id: '' }),
      })
      ;(globalThis as any).fetch = mockFetch

      await startConversation('你好', [], 'ctf', true, { assistant_model: 'ds', assistant_reasoning_effort: 'high' })

      expect(JSON.parse(mockFetch.mock.calls[0][1].body)).toEqual({
        brief: '你好', scenario: 'ctf', ask_only: true, assistant_model: 'ds', assistant_reasoning_effort: 'high',
      })
    })

    it('选不了时抛出服务端给的原因（400）', async () => {
      ;(globalThis as any).fetch = vi.fn().mockResolvedValue({
        ok: false,
        status: 400,
        json: () => Promise.resolve({ error: '给助手选的模型不合法: 模型不存在或已停用' }),
      })

      const err = await startConversation('你好', [], undefined, true, { assistant_model: 'gone', assistant_reasoning_effort: '' }).catch((e: unknown) => e)
      expect(err).toBeInstanceOf(ApiError)
      expect((err as ApiError).detail).toBe('给助手选的模型不合法: 模型不存在或已停用')
    })

    it('请求失败时抛出错误（含后端 error body）', async () => {
      const mockFetch = vi.fn().mockResolvedValue({
        ok: false,
        status: 500,
        json: async () => ({ error: '内部错误' }),
      })
      ;(globalThis as any).fetch = mockFetch

      await expect(listConversations()).rejects.toThrow('GET 500: 内部错误')
    })
  })

  describe('多轮方法', () => {
    it('followUp POST 到 /conversations/:id/messages 带 content', async () => {
      const mockFetch = vi.fn().mockResolvedValue({
        ok: true,
        status: 200,
        json: vi.fn().mockResolvedValue({ intent: 'action', task_id: 't-new' }),
      })
      ;(globalThis as any).fetch = mockFetch

      const result = await followUp('c1', '深挖')

      expect(mockFetch).toHaveBeenCalledWith('/api/conversations/c1/messages', expect.objectContaining({ method: 'POST', body: JSON.stringify({ content: '深挖' }) }))
      expect(result.intent).toBe('action')
    })

    it('followUp 非 2xx 抛错（busy 判定已异步化，无 409 特例）', async () => {
      const mockFetch = vi.fn().mockResolvedValue({
        ok: false,
        status: 500,
        json: vi.fn().mockResolvedValue({}),
      })
      ;(globalThis as any).fetch = mockFetch

      await expect(followUp('c1', 'x')).rejects.toThrow('500')
    })

  })

  describe('会话管理', () => {
    it('deleteConversation DELETE 到 /conversations/:id', async () => {
      const mockFetch = vi.fn().mockResolvedValue({ ok: true, status: 200, json: () => Promise.resolve({ deleted: true }) })
      ;(globalThis as any).fetch = mockFetch

      await deleteConversation('c1')

      expect(mockFetch).toHaveBeenCalledWith('/api/conversations/c1', expect.objectContaining({ method: 'DELETE' }))
    })

    it('deleteConversation 失败抛 ApiError，带状态码与服务端给的原因', async () => {
      ;(globalThis as any).fetch = vi.fn().mockResolvedValue({
        ok: false,
        status: 409,
        json: () => Promise.resolve({ error: '对话关联的任务仍在进行，先停止再删除', task_active: true }),
      })

      const err = await deleteConversation('c1').catch((e: unknown) => e)
      expect(err).toBeInstanceOf(ApiError)
      expect((err as ApiError).status).toBe(409)
      expect((err as ApiError).detail).toBe('对话关联的任务仍在进行，先停止再删除')
    })

    it('renameConversation PATCH title', async () => {
      const mockFetch = vi.fn().mockResolvedValue({ ok: true, status: 200, json: () => Promise.resolve({ title: '新标题' }) })
      ;(globalThis as any).fetch = mockFetch

      await renameConversation('c1', '新标题')

      expect(mockFetch).toHaveBeenCalledWith(
        '/api/conversations/c1',
        expect.objectContaining({ method: 'PATCH', body: JSON.stringify({ title: '新标题' }) }),
      )
    })
  })

  describe('给助手选模型', () => {
    it('setAssistantModel PUT 到 /conversations/:id/assistant-model，返回记下的选择', async () => {
      const mockFetch = vi.fn().mockResolvedValue({ ok: true, status: 200, json: () => Promise.resolve({ assistant_model: 'ds' }) })
      ;(globalThis as any).fetch = mockFetch

      const saved = await setAssistantModel('c1', { assistant_model: 'ds', assistant_reasoning_effort: '' })

      expect(mockFetch).toHaveBeenCalledWith(
        '/api/conversations/c1/assistant-model',
        expect.objectContaining({ method: 'PUT', body: JSON.stringify({ assistant_model: 'ds', assistant_reasoning_effort: '' }) }),
      )
      expect(saved).toEqual({ assistant_model: 'ds' })
    })

    it('listAssistantModels GET /conversations/assistant-models', async () => {
      const options = { models: [{ code: 'ds', name: 'DeepSeek V4', model: 'deepseek-v4', reasoning_effort: '' }], defaults: [] }
      const mockFetch = vi.fn().mockResolvedValue({ ok: true, status: 200, json: () => Promise.resolve(options) })
      ;(globalThis as any).fetch = mockFetch

      expect(await listAssistantModels()).toEqual(options)
      expect(mockFetch).toHaveBeenCalledWith('/api/conversations/assistant-models')
    })
  })
})
