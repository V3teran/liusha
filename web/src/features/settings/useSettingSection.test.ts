import { act, renderHook, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getSettings, patchSettings, resetSettings } from '@/api/settings'
import type { SettingsDetail } from '@/api/types'
import { settingsPatchOf, useSettingSection } from './useSettingSection'

vi.mock('@/api/settings', () => ({
  getSettings: vi.fn(),
  patchSettings: vi.fn(),
  resetSettings: vi.fn(),
}))

const mGet = vi.mocked(getSettings)
const mPatch = vi.mocked(patchSettings)
const mReset = vi.mocked(resetSettings)

// 夹具按代理过滤组的形状取子集：一个数值字段 + 一个名单字段，足够覆盖两类提交形态
type Fixture = { max_request_body_bytes: number; allow_hosts: string[] }

const saved: Fixture = { max_request_body_bytes: 100, allow_hosts: ['a.com'] }

function detail(values: Fixture, overrides: Record<string, never> = {}): SettingsDetail<Fixture> {
  return { values, defaults: values, overrides } as never
}

function deferred<T>() {
  let resolve!: (v: T) => void
  const promise = new Promise<T>((r) => {
    resolve = r
  })
  return { promise, resolve }
}

function renderSection(group: 'proxy_filter' = 'proxy_filter') {
  return renderHook(() => useSettingSection(group))
}

async function renderLoaded(values: Fixture = saved) {
  mGet.mockResolvedValue(detail(values) as never)
  const h = renderSection()
  await waitFor(() => expect(h.result.current.loading).toBe(false))
  return h
}

describe('settingsPatchOf 草稿 → PATCH 载荷', () => {
  it('只装改动的字段：数值为新值，名单为 on/off', () => {
    const draft = { max_request_body_bytes: 200, allow_hosts: ['a.com', 'b.com'] }
    expect(settingsPatchOf(saved, draft)).toEqual({
      max_request_body_bytes: 200,
      allow_hosts: { on: ['b.com'], off: [] },
    })
  })

  it('没变的字段不进载荷', () => {
    expect(settingsPatchOf(saved, { ...saved })).toEqual({})
  })
})

describe('useSettingSection 一组设置的编辑生命周期', () => {
  beforeEach(() => {
    mGet.mockReset()
    mPatch.mockReset()
    mReset.mockReset()
  })

  it('挂载加载该组生效值，detail 与草稿同值、不脏', async () => {
    const h = await renderLoaded()
    expect(mGet).toHaveBeenCalledWith('proxy_filter')
    expect(h.result.current.detail?.values).toEqual(saved)
    expect(h.result.current.draft).toEqual(saved)
    expect(h.result.current.isDirty).toBe(false)
    expect(h.result.current.error).toBe('')
  })

  it('加载失败把原因写进 error', async () => {
    mGet.mockRejectedValue(new Error('服务不可达'))
    const h = renderSection()
    await waitFor(() => expect(h.result.current.loading).toBe(false))
    expect(h.result.current.error).toBe('服务不可达')
    expect(h.result.current.detail).toBeNull()
  })

  it('patch 合并进草稿并清掉已保存标记', async () => {
    const h = await renderLoaded()
    act(() => h.result.current.patch({ max_request_body_bytes: 300 }))
    expect(h.result.current.draft).toEqual({ ...saved, max_request_body_bytes: 300 })
    expect(h.result.current.isDirty).toBe(true)
    expect(h.result.current.saved).toBe(false)
  })

  it('名单仅换序或重复不算修改，恢复其它字段时也不覆盖服务端的新名单', async () => {
    const h = await renderLoaded({ ...saved, allow_hosts: ['a.com', 'b.com'] })
    act(() => h.result.current.patch({ allow_hosts: ['b.com', 'a.com', 'a.com'] }))
    expect(h.result.current.isDirty).toBe(false)
    await act(() => h.result.current.onSave())
    expect(mPatch).not.toHaveBeenCalled()
    mReset.mockResolvedValue(detail(saved) as never)
    await act(() => h.result.current.resetField('max_request_body_bytes'))
    expect(h.result.current.draft).toEqual(saved)
  })

  it('保存只提交改动的字段', async () => {
    mPatch.mockResolvedValue(detail({ max_request_body_bytes: 200, allow_hosts: ['a.com', 'b.com'] }) as never)
    const h = await renderLoaded()
    await act(async () => {
      h.result.current.patch({ max_request_body_bytes: 200, allow_hosts: ['a.com', 'b.com'] })
    })
    await act(async () => {
      await h.result.current.onSave()
    })
    expect(mPatch).toHaveBeenCalledWith('proxy_filter', {
      max_request_body_bytes: 200,
      allow_hosts: { on: ['b.com'], off: [] },
    })
    expect(h.result.current.saved).toBe(true)
    expect(h.result.current.isDirty).toBe(false)
  })

  it('草稿与已保存值相同就不发保存请求', async () => {
    const h = await renderLoaded()
    await act(async () => {
      await h.result.current.onSave()
    })
    expect(mPatch).not.toHaveBeenCalled()
  })

  it('保存失败显示原因、草稿保留可重试', async () => {
    mPatch.mockRejectedValue(new Error('配额不足'))
    const h = await renderLoaded()
    await act(async () => {
      h.result.current.patch({ max_request_body_bytes: 500 })
    })
    await act(async () => {
      await h.result.current.onSave()
    })
    expect(h.result.current.error).toBe('配额不足')
    expect(h.result.current.saved).toBe(false)
    expect(h.result.current.draft).toEqual({ ...saved, max_request_body_bytes: 500 })
    expect(h.result.current.saving).toBe(false)
  })

  it('保存期间的继续编辑保留：仍等于提交快照的字段换成新的已保存值', async () => {
    const d = deferred<SettingsDetail<Fixture>>()
    mPatch.mockReturnValue(d.promise as never)
    const fresh: Fixture = { max_request_body_bytes: 200, allow_hosts: ['a.com'] }
    const h = await renderLoaded()
    await act(async () => {
      h.result.current.patch({ max_request_body_bytes: 200 })
    })
    await act(async () => {
      void h.result.current.onSave()
    })
    // 请求在途时又编辑了另一个字段
    act(() => h.result.current.patch({ allow_hosts: ['a.com', 'late.com'] }))
    await act(async () => {
      d.resolve(detail(fresh) as never)
    })
    await waitFor(() => expect(h.result.current.saving).toBe(false))
    expect(h.result.current.draft).toEqual({ max_request_body_bytes: 200, allow_hosts: ['a.com', 'late.com'] })
  })

  it('放弃把草稿回到已保存值', async () => {
    const h = await renderLoaded()
    act(() => h.result.current.patch({ allow_hosts: [] }))
    act(() => h.result.current.discard())
    expect(h.result.current.draft).toEqual(saved)
    expect(h.result.current.isDirty).toBe(false)
  })

  it('恢复单个字段：请求按字段发出，该字段换成新值、其它未保存编辑保留', async () => {
    const fresh: Fixture = { max_request_body_bytes: 100, allow_hosts: ['factory.com'] }
    mReset.mockResolvedValue(detail(fresh) as never)
    const h = await renderLoaded()
    // 请求体上限上有一份未保存的编辑，恢复的是白名单
    act(() => h.result.current.patch({ max_request_body_bytes: 999 }))
    await act(async () => {
      await h.result.current.resetField('allow_hosts')
    })
    expect(mReset).toHaveBeenCalledWith('proxy_filter', 'allow_hosts')
    expect(h.result.current.resetting).toBeNull()
    expect(h.result.current.draft).toEqual({ max_request_body_bytes: 999, allow_hosts: ['factory.com'] })
  })

  it('整组恢复：草稿整体换成恢复后的生效值', async () => {
    const fresh: Fixture = { max_request_body_bytes: 77, allow_hosts: ['factory.com'] }
    mReset.mockResolvedValue(detail(fresh) as never)
    const h = await renderLoaded()
    act(() => h.result.current.patch({ max_request_body_bytes: 999, allow_hosts: ['x.com'] }))
    await act(async () => {
      await h.result.current.resetField()
    })
    expect(mReset).toHaveBeenCalledWith('proxy_filter', undefined)
    expect(h.result.current.draft).toEqual(fresh)
  })

  it('恢复失败把原因写进 error、正在恢复标记清掉', async () => {
    mReset.mockRejectedValue(new Error('恢复失败：服务返回 500'))
    const h = await renderLoaded()
    await act(async () => {
      await h.result.current.resetField('allow_hosts')
    })
    expect(h.result.current.error).toContain('恢复失败')
    expect(h.result.current.resetting).toBeNull()
  })
})
