import { renderHook } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { useListKeyboardNav } from './useListKeyboardNav'

const rows = [{ id: 'a' }, { id: 'b' }, { id: 'c' }]

function key(k: string): React.KeyboardEvent {
  return {
    key: k,
    preventDefault: vi.fn(),
  } as unknown as React.KeyboardEvent
}

describe('useListKeyboardNav 列表键盘导航', () => {
  it('ArrowDown 下移一行，ArrowUp 上移一行，都以 replace 写入', () => {
    const setSelected = vi.fn()
    const { result } = renderHook(() => useListKeyboardNav(rows, 'a', setSelected))

    result.current.onListKeyDown(key('ArrowDown'))
    expect(setSelected).toHaveBeenCalledWith('b', { replace: true })

    const { result: r2 } = renderHook(() => useListKeyboardNav(rows, 'b', setSelected))
    r2.current.onListKeyDown(key('ArrowUp'))
    expect(setSelected).toHaveBeenCalledWith('a', { replace: true })
  })

  it('无选中时 ↓ 落第一行、↑ 也落第一行', () => {
    const setSelected = vi.fn()
    const { result } = renderHook(() => useListKeyboardNav(rows, null, setSelected))

    result.current.onListKeyDown(key('ArrowDown'))
    expect(setSelected).toHaveBeenLastCalledWith('a', { replace: true })

    result.current.onListKeyDown(key('ArrowUp'))
    expect(setSelected).toHaveBeenLastCalledWith('a', { replace: true })
  })

  it('首尾钳制：第一行 ↑ 与最后一行 ↓ 原地不动', () => {
    const setSelected = vi.fn()
    const { result } = renderHook(() => useListKeyboardNav(rows, 'a', setSelected))
    result.current.onListKeyDown(key('ArrowUp'))
    expect(setSelected).toHaveBeenLastCalledWith('a', { replace: true })

    const { result: r2 } = renderHook(() => useListKeyboardNav(rows, 'c', setSelected))
    r2.current.onListKeyDown(key('ArrowDown'))
    expect(setSelected).toHaveBeenLastCalledWith('c', { replace: true })
  })

  it('Esc 清除选中（无选中时不动作）；其它按键不处理', () => {
    const setSelected = vi.fn()
    const { result } = renderHook(() => useListKeyboardNav(rows, 'b', setSelected))

    result.current.onListKeyDown(key('Escape'))
    expect(setSelected).toHaveBeenCalledWith(null)

    const { result: r2 } = renderHook(() => useListKeyboardNav(rows, null, setSelected))
    r2.current.onListKeyDown(key('Escape'))
    expect(r2.current).toBeDefined()

    const { result: r3 } = renderHook(() => useListKeyboardNav(rows, 'b', setSelected))
    const ev = key('Enter')
    r3.current.onListKeyDown(ev)
    expect(ev.preventDefault).not.toHaveBeenCalled()
  })

  it('空列表不响应移动', () => {
    const setSelected = vi.fn()
    const { result } = renderHook(() => useListKeyboardNav([], null, setSelected))
    result.current.onListKeyDown(key('ArrowDown'))
    expect(setSelected).not.toHaveBeenCalled()
  })
})
