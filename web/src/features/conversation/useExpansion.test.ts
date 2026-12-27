import { act, renderHook } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { useExpansion } from './useExpansion'

// 展开状态集中在时间线持有（一轮出终稿换位置重挂时不丢）：这里守的是它本身的行为——
// 两份状态（折叠组、调用卡）独立，切换互不串。
describe('useExpansion 时间线的展开状态', () => {
  it('缺省全部收起；toggle 开再 toggle 关', () => {
    const { result } = renderHook(() => useExpansion())
    expect(result.current.isFoldOpen('step-a:process')).toBe(false)

    act(() => result.current.toggleFold('step-a:process'))
    expect(result.current.isFoldOpen('step-a:process')).toBe(true)

    act(() => result.current.toggleFold('step-a:process'))
    expect(result.current.isFoldOpen('step-a:process')).toBe(false)
  })

  it('折叠组与调用卡两份状态互不干扰', () => {
    const { result } = renderHook(() => useExpansion())
    act(() => {
      result.current.toggleFold('step-a')
      result.current.toggleCall(7)
    })
    expect(result.current.isFoldOpen('step-a')).toBe(true)
    expect(result.current.isCallOpen(7)).toBe(true)
    expect(result.current.isCallOpen(8)).toBe(false)

    // 关掉调用卡不影响折叠组
    act(() => result.current.toggleCall(7))
    expect(result.current.isCallOpen(7)).toBe(false)
    expect(result.current.isFoldOpen('step-a')).toBe(true)
  })

  it('各标识独立开合', () => {
    const { result } = renderHook(() => useExpansion())
    act(() => {
      result.current.toggleFold('a')
      result.current.toggleFold('b')
      result.current.toggleFold('b')
    })
    expect(result.current.isFoldOpen('a')).toBe(true)
    expect(result.current.isFoldOpen('b')).toBe(false)
  })
})
