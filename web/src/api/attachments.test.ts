import { describe, expect, it, vi, afterEach } from 'vitest'
import { attachmentDownloadUrl, uploadAttachment } from './attachments'

const nativeFetch = globalThis.fetch
afterEach(() => {
  ;(globalThis as any).fetch = nativeFetch
  vi.clearAllMocks()
})

describe('附件域 API', () => {
  it('上传走 FormData，未绑会话落 /attachments', async () => {
    const fn = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: () => Promise.resolve({ name: '报告.pdf', size: 12, path: '.staging/c1/u/报告.pdf' }),
    })
    ;(globalThis as any).fetch = fn

    const file = new File(['内容'], '报告.pdf')
    await expect(uploadAttachment(file)).resolves.toEqual({
      name: '报告.pdf',
      size: 12,
      path: '.staging/c1/u/报告.pdf',
    })
    expect(fn).toHaveBeenCalledWith('/api/attachments', expect.objectContaining({ method: 'POST' }))
    const body = (fn.mock.calls[0] as unknown as [string, RequestInit])[1].body as FormData
    expect(body.get('file')).toBeTruthy()
    expect(body.get('conversation_id')).toBeNull()
  })

  it('带会话上传落会话子路径并带 conversation_id', async () => {
    const fn = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: () => Promise.resolve({ name: 'a.txt', size: 1, path: '.staging/x' }),
    })
    ;(globalThis as any).fetch = fn

    await uploadAttachment(new File(['x'], 'a.txt'), 'conv-1')
    expect(fn).toHaveBeenCalledWith(
      '/api/conversations/conv-1/attachments',
      expect.objectContaining({ method: 'POST' }),
    )
    const body = (fn.mock.calls[0] as unknown as [string, RequestInit])[1].body as FormData
    expect(body.get('conversation_id')).toBe('conv-1')
  })

  it('上传失败抛中文错误并带后端原因', async () => {
    ;(globalThis as any).fetch = vi.fn().mockResolvedValue({
      ok: false,
      status: 413,
      json: () => Promise.resolve({ error: '附件超过大小上限' }),
    })

    await expect(uploadAttachment(new File(['x'], 'a.txt'))).rejects.toThrow(
      '上传失败 413: 附件超过大小上限',
    )
  })

  it('非 JSON 错误体回退状态码', async () => {
    ;(globalThis as any).fetch = vi.fn().mockResolvedValue({
      ok: false,
      status: 502,
      json: () => Promise.reject(new Error('不是 JSON')),
    })

    await expect(uploadAttachment(new File(['x'], 'a.txt'))).rejects.toThrow('上传失败 502')
  })

  it('下载地址经 raw 通道并转义路径', () => {
    expect(attachmentDownloadUrl('a b/报告.pdf')).toBe(
      '/api/workspaces/raw?path=' + encodeURIComponent('a b/报告.pdf'),
    )
  })
})
