import { describe, expect, it, vi, afterEach } from 'vitest'
import {
  createCorpusEntry,
  deleteCorpusEntry,
  getCorpusEntry,
  getCorpusFacets,
  getCorpusStatus,
  importCorpus,
  listCorpus,
  previewCorpusImport,
  searchCorpus,
  updateCorpusEntry,
} from './corpus'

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

describe('知识库域 API', () => {
  it('listCorpus：缺省排序不进参数，failed 才进', async () => {
    const fn = mockJson(200, { items: [], total: 0 })
    ;(globalThis as any).fetch = fn

    await listCorpus({ search: '注入', scenario: 'ctf', general: false, source: '', sort: 'updated' }, 1, 20)
    const url = (fn.mock.calls[0] as unknown as string[])[0] as string
    expect(url).toContain('/api/corpus?')
    expect(url).toContain('search=' + encodeURIComponent('注入'))
    expect(url).toContain('scenario=ctf')
    expect(url).not.toContain('sort')

    await listCorpus({ search: '', scenario: '', general: true, source: '', sort: 'failed' }, 2, 20)
    const url2 = (fn.mock.calls[1] as unknown as string[])[0] as string
    expect(url2).toContain('general=true')
    expect(url2).not.toContain('scenario=')
    expect(url2).toContain('sort=failed')
    expect(url2).toContain('page=2')
    expect(url2).toContain('size=20')
  })

  it('分面、状态与单条读取的端点', async () => {
    const fn = mockJson(200, {})
    ;(globalThis as any).fetch = fn

    await getCorpusFacets({ search: 'x', scenario: 'ctf', general: false, source: '', sort: 'updated' })
    await getCorpusStatus()
    await getCorpusEntry('k1')
    const urls = fn.mock.calls.map((c) => c[0] as string)
    expect(urls[0]).toContain('/api/corpus/facets?')
    expect(urls[0]).toContain('scenario=ctf')
    expect(urls).toContain('/api/corpus/status')
    expect(urls).toContain('/api/corpus/k1')
  })

  it('新建 POST、修改只提交改动字段、删除 DELETE', async () => {
    const fn = mockJson(200, {})
    ;(globalThis as any).fetch = fn

    await createCorpusEntry({ title: '标题', content: '正文' } as never)
    expect(fn).toHaveBeenCalledWith('/api/corpus', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ title: '标题', content: '正文' }),
    })

    await updateCorpusEntry('k1', { title: '新标题' } as never)
    expect(fn).toHaveBeenCalledWith('/api/corpus/k1', {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ title: '新标题' }),
    })

    await deleteCorpusEntry('k1')
    expect(fn).toHaveBeenCalledWith('/api/corpus/k1', { method: 'DELETE' })
  })

  it('searchCorpus POST 查询与场景（空场景 = 无场景任务视角）', async () => {
    const fn = mockJson(200, { hits: [] })
    ;(globalThis as any).fetch = fn

    await searchCorpus('怎么绕过', 'ctf')
    expect(fn).toHaveBeenCalledWith('/api/corpus/search', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ query: '怎么绕过', scenario: 'ctf' }),
    })
  })

  it('导入预览：dry_run 进表单，返回 sections', async () => {
    const fn = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: () => Promise.resolve({ sections: [{ file: 'a.md', title: '条目', content: '正文', duplicate: false }] }),
    })
    ;(globalThis as any).fetch = fn

    const file = new File(['# 条目\n正文'], 'a.md')
    await expect(previewCorpusImport([file])).resolves.toHaveLength(1)
    expect(fn).toHaveBeenCalledWith('/api/corpus/import', expect.objectContaining({ method: 'POST' }))
    const body = (fn.mock.calls[0] as unknown as [string, RequestInit])[1].body as FormData
    expect(body.get('dry_run')).toBe('true')
    expect(body.get('files')).toBeTruthy()
  })

  it('正式导入带场景；null = 通用知识', async () => {
    const fn = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: () => Promise.resolve({ imported: 2, duplicates: 1 }),
    })
    ;(globalThis as any).fetch = fn

    const file = new File(['x'], 'a.md')
    await importCorpus([file], 'ctf')
    let body = (fn.mock.calls[0] as unknown as [string, RequestInit])[1].body as FormData
    expect(body.get('scenario')).toBe('ctf')
    expect(body.get('dry_run')).toBeNull()

    await importCorpus([file], null)
    body = (fn.mock.calls[1] as unknown as [string, RequestInit])[1].body as FormData
    expect(body.get('scenario')).toBeNull()
  })
})
