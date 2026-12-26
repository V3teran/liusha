import { act, renderHook } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { useDirtyDraft } from './useDirtyDraft'

interface Draft {
  name: string
  enabled: boolean
}

const initial: Draft = { name: '原名', enabled: true }

describe('useDirtyDraft 草稿编辑状态机', () => {
  it('open 拍基线快照；未改动时 isDirty 为假', () => {
    const { result } = renderHook(() => useDirtyDraft<Draft>())
    expect(result.current.draft).toBeNull()
    expect(result.current.isDirty).toBe(false)

    act(() => result.current.open(initial))
    expect(result.current.draft).toEqual(initial)
    expect(result.current.isDirty).toBe(false)
  })

  it('patch 改动后 isDirty 为真；reset 回滚到基线', () => {
    const { result } = renderHook(() => useDirtyDraft<Draft>())
    act(() => result.current.open(initial))

    act(() => result.current.patch({ name: '新名' }))
    expect(result.current.isDirty).toBe(true)
    expect(result.current.draft?.name).toBe('新名')

    act(() => result.current.reset())
    expect(result.current.draft).toEqual(initial)
    expect(result.current.isDirty).toBe(false)
  })

  it('close 清空草稿与基线', () => {
    const { result } = renderHook(() => useDirtyDraft<Draft>())
    act(() => result.current.open(initial))
    act(() => result.current.close())
    expect(result.current.draft).toBeNull()
    expect(result.current.baseline).toBeNull()
    expect(result.current.isDirty).toBe(false)
  })

  it('rebase 换基线并经 merge 重算草稿（在途编辑由 merge 决定保留）', () => {
    const { result } = renderHook(() => useDirtyDraft<Draft>())
    act(() => result.current.open(initial))
    act(() => result.current.patch({ name: '在途编辑' }))

    // 服务端保存后的最新值：名称被另一处改了；merge 展开在途草稿并保留本地名称
    const serverNext: Draft = { name: '服务端值', enabled: false }
    act(() => result.current.rebase(serverNext, (cur) => ({ ...cur, name: cur.name })))

    expect(result.current.baseline).toEqual(serverNext)
    expect(result.current.draft).toEqual({ name: '在途编辑', enabled: true }) // enabled 随本地草稿
    expect(result.current.isDirty).toBe(true) // 名称仍与基线不同
  })

  it('isEmpty 谓词参与 dirty 判定（空草稿不算脏）', () => {
    const { result } = renderHook(() =>
      useDirtyDraft<Draft>((d) => d.name === '' && !d.enabled),
    )
    act(() => result.current.open({ name: '', enabled: false }))
    act(() => result.current.patch({ name: '' }))
    expect(result.current.isDirty).toBe(false)
  })

  it('对 null 草稿 patch 不动作', () => {
    const { result } = renderHook(() => useDirtyDraft<Draft>())
    act(() => result.current.patch({ name: 'x' }))
    expect(result.current.draft).toBeNull()
  })
})
