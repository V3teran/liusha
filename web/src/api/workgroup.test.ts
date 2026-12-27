import { describe, expect, it, vi, afterEach } from 'vitest'
import {
  deleteAnnouncement,
  getAnnouncementHistory,
  getWorkgroup,
  putAnnouncement,
} from './workgroup'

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

describe('工作群域 API', () => {
  it('getWorkgroup GET 会话子路径', async () => {
    const fn = mockJson(200, { members: [] })
    ;(globalThis as any).fetch = fn

    await getWorkgroup('c1')
    expect(fn).toHaveBeenCalledWith('/api/conversations/c1/workgroup')
  })

  it('公告历史 GET history 子路径', async () => {
    const fn = mockJson(200, { items: [] })
    ;(globalThis as any).fetch = fn

    await getAnnouncementHistory('c1')
    expect(fn).toHaveBeenCalledWith('/api/conversations/c1/announcement/history')
  })

  it('发布公告 PUT 带 content 与版本号', async () => {
    const fn = mockJson(200, { version: 2 })
    ;(globalThis as any).fetch = fn

    await putAnnouncement('c1', '一条约定', 1)
    expect(fn).toHaveBeenCalledWith('/api/conversations/c1/announcement', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ content: '一条约定', version: 1 }),
    })
  })

  it('删除公告 DELETE 带版本号查询参数', async () => {
    const fn = mockJson(200, { version: 3 })
    ;(globalThis as any).fetch = fn

    await deleteAnnouncement('c1', 2)
    expect(fn).toHaveBeenCalledWith('/api/conversations/c1/announcement?version=2', {
      method: 'DELETE',
    })
  })
})
