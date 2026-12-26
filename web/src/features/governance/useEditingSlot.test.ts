import { act, renderHook } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

// confirmDiscard 弹的是 window.confirm：按桩的返回值决定换不换编辑器。
const confirmMock = vi.fn()
vi.mock('@/components/ui/confirm', () => ({ confirmDiscard: () => confirmMock() }))

import { useEditingSlot } from './useEditingSlot'

describe('useEditingSlot 同一时刻只开一个行内编辑器', () => {
  beforeEach(() => {
    confirmMock.mockReset()
  })

  it('switchTo 无改动时直接切换', async () => {
    const { result } = renderHook(() => useEditingSlot())
    await act(async () => {
      await result.current.switchTo('row-1')
    })
    expect(result.current.editing).toBe('row-1')
  })

  it('有未保存改动时先确认：确认丢弃才切换、取消留在原地', async () => {
    const { result } = renderHook(() => useEditingSlot())
    await act(async () => {
      await result.current.switchTo('row-1')
      result.current.setDirty(true)
    })

    confirmMock.mockResolvedValue(false) // 用户取消
    await act(async () => {
      await result.current.switchTo('row-2')
    })
    expect(result.current.editing).toBe('row-1')

    confirmMock.mockResolvedValue(true) // 用户确认丢弃
    await act(async () => {
      await result.current.switchTo('row-2')
    })
    expect(result.current.editing).toBe('row-2')
  })

  it('finish 直接收起并清掉脏标记（保存成功路径不再问）', async () => {
    const { result } = renderHook(() => useEditingSlot())
    await act(async () => {
      await result.current.switchTo('row-1')
      result.current.setDirty(true)
    })
    act(() => result.current.finish())
    expect(result.current.editing).toBeNull()

    // 脏标记已清：下一次切换不再问
    confirmMock.mockImplementation(() => {
      throw new Error('保存成功后不应再弹确认')
    })
    await act(async () => {
      await result.current.switchTo('row-2')
    })
    expect(result.current.editing).toBe('row-2')
  })
})

