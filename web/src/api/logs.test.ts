import { afterEach, describe, expect, it, vi } from 'vitest'
import { readLogs } from './logs'

const FILTERS = { process: '', instance: '', level: '', search: '' }

describe('readLogs', () => {
  afterEach(() => vi.unstubAllGlobals())

  // 游标带文件身份回传（name:file:offset）：身份丢了，后端认不出文件已轮转，旧偏移会落进新文件中间
  it('游标按 name:file:offset 回传文件身份', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ entries: [], cursors: {}, reset: [], truncated: [] }), { status: 200 }),
    )
    vi.stubGlobal('fetch', fetchMock)

    await readLogs(FILTERS, { serve: { file: '1000004-2a', offset: 120 }, api: { file: '', offset: 0 } }, 100)

    const url = new URL(fetchMock.mock.calls[0][0] as string, 'http://x')
    expect(url.searchParams.get('cursor')).toBe('serve:1000004-2a:120,api::0')
  })
})
