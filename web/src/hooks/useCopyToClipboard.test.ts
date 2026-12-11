import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { toast } from '@/components/ui/toast'
import { useCopyToClipboard } from './useCopyToClipboard'

describe('useCopyToClipboard', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText: vi.fn().mockResolvedValue(undefined) },
      configurable: true,
    })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('复制成功后 copiedKey 置为传入 key，1.6s 后自动恢复', async () => {
    const { result } = renderHook(() => useCopyToClipboard())

    await act(async () => {
      await result.current.copy('rid', 'req-123')
    })
    expect(navigator.clipboard.writeText).toHaveBeenCalledWith('req-123')
    expect(result.current.copiedKey).toBe('rid')

    act(() => {
      vi.advanceTimersByTime(1600)
    })
    expect(result.current.copiedKey).toBe('')
  })

  it('连续复制不同 key，只有最新的 key 处于已复制态', async () => {
    const { result } = renderHook(() => useCopyToClipboard())

    await act(async () => {
      await result.current.copy('a', 'text-a')
    })
    expect(result.current.copiedKey).toBe('a')

    await act(async () => {
      await result.current.copy('b', 'text-b')
    })
    expect(result.current.copiedKey).toBe('b')
  })

  it('原生剪贴板不可用（http 部署）时退回 execCommand，照样标为已复制', async () => {
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText: vi.fn().mockRejectedValue(new Error('denied')) },
      configurable: true,
    })
    const exec = vi.fn().mockReturnValue(true)
    Object.defineProperty(document, 'execCommand', { value: exec, configurable: true })
    const { result } = renderHook(() => useCopyToClipboard())

    await act(async () => {
      await result.current.copy('x', 'text')
    })
    expect(exec).toHaveBeenCalledWith('copy')
    expect(result.current.copiedKey).toBe('x')
  })

  it('两条路都不通：不标已复制、不抛错，提示手动复制', async () => {
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText: vi.fn().mockRejectedValue(new Error('denied')) },
      configurable: true,
    })
    Object.defineProperty(document, 'execCommand', { value: vi.fn().mockReturnValue(false), configurable: true })
    const errorSpy = vi.spyOn(toast, 'error')
    const { result } = renderHook(() => useCopyToClipboard())

    await act(async () => {
      await result.current.copy('x', 'text')
    })
    expect(result.current.copiedKey).toBe('')
    expect(errorSpy).toHaveBeenCalledWith(expect.stringContaining('手动'))
  })

  it('卸载时清理挂起的 timer', async () => {
    const { result, unmount } = renderHook(() => useCopyToClipboard())
    await act(async () => {
      await result.current.copy('rid', 'req-123')
    })
    unmount()
    // 卸载后 timer 触发不应抛错（clearTimeout 已执行，advance 应为 no-op）
    expect(() => vi.advanceTimersByTime(2000)).not.toThrow()
  })
})
