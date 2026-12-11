import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, errorText } from './client'
import { downloadWorkspacePath, mkdirWorkspace, putWorkspaceFile } from './workspaces'

// fetch 污染治理（同 client.test.ts）：本文件替换 globalThis.fetch，泄漏会让排在后面的页面测试
// 打到残留 mock 上。每个用例后强制还原原生 fetch。
const nativeFetch = globalThis.fetch
afterEach(() => {
  ;(globalThis as any).fetch = nativeFetch
  vi.restoreAllMocks()
})

// rejected 是一个失败响应：ok=false，错误体按后端的单出口 {"error": "<中文原因>"}。
function rejected(status: number, body: unknown = { error: '服务出错' }) {
  return {
    ok: false,
    status,
    json: vi.fn().mockResolvedValue(body),
    blob: vi.fn().mockResolvedValue(new Blob()),
  }
}

// 这三个调用曾经只抛「mkdir <路径>: 400」「PUT <路径>: 400」「下载 <路径>: 500」：服务端说清的原因
// （顶层点目录只读、路径穿越、磁盘写满……）到了界面只剩一个状态码。失败一律带着原因交出去，
// 调用方照 errorText 原样显示——实测在界面上新建顶层点目录，看到的是「创建失败：mkdir .x: 400」。
describe('工作空间接口的失败带着服务端的原因', () => {
  it('新建目录被拒：界面能显示原因', async () => {
    ;(globalThis as any).fetch = vi.fn().mockResolvedValue(rejected(400, { error: '顶层以点开头的目录是系统自己的工作目录' }))
    const err = await mkdirWorkspace('.exec/x').catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect(errorText(err, '未知错误')).toBe('顶层以点开头的目录是系统自己的工作目录')
  })

  it('保存文件被拒', async () => {
    ;(globalThis as any).fetch = vi.fn().mockResolvedValue(rejected(400, { error: '路径穿越序列: "../x"' }))
    const err = await putWorkspaceFile('a/../b.txt', new Uint8Array()).catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect(errorText(err, '服务出错')).toBe('路径穿越序列: "../x"')
  })

  it('下载失败', async () => {
    ;(globalThis as any).fetch = vi.fn().mockResolvedValue(rejected(500, { error: '读文件失败' }))
    const err = await downloadWorkspacePath('t/out/a.txt').catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect(errorText(err, '服务出错')).toBe('读文件失败')
  })

  it('错误体不是 JSON（网关等）时退回「兜底文案（服务返回 状态码）」', async () => {
    ;(globalThis as any).fetch = vi.fn().mockResolvedValue({ ok: false, status: 502, json: vi.fn().mockRejectedValue(new Error('not json')) })
    const err = await mkdirWorkspace('t/out').catch((e: unknown) => e)
    expect(errorText(err, '未知错误')).toBe('未知错误（服务返回 502）')
  })

  it('新建目录发的是带 dir=1 的 PUT，成功不抛', async () => {
    const f = vi.fn().mockResolvedValue({ ok: true, status: 204 })
    ;(globalThis as any).fetch = f
    await expect(mkdirWorkspace('t/out/dir')).resolves.toBeUndefined()
    expect(f).toHaveBeenCalledWith('/api/workspaces/content?path=t%2Fout%2Fdir&dir=1', { method: 'PUT' })
  })
})
