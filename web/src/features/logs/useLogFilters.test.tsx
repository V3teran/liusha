import { act, renderHook } from '@testing-library/react'
import { MemoryRouter, useLocation } from 'react-router-dom'
import type { ReactNode } from 'react'
import { describe, expect, it } from 'vitest'
import { useLogFilters } from './useLogFilters'

// MemoryRouter 提供 useSearchParams 上下文，并挂一个 useLocation 探针断言筛选确实写回了 URL。
function renderFilters(initialEntry = '/logs') {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <MemoryRouter initialEntries={[initialEntry]}>{children}</MemoryRouter>
  )
  return renderHook(
    () => {
      const state = useLogFilters()
      const search = useLocation().search
      return { ...state, search }
    },
    { wrapper },
  )
}

describe('useLogFilters 日志筛选的 URL 状态', () => {
  it('缺省：四个筛选全空', () => {
    const { result } = renderFilters()
    expect(result.current.filters).toEqual({ process: '', instance: '', level: '', search: '' })
  })

  it('从 URL 还原筛选（刷新/分享链接都能回来）', () => {
    const { result } = renderFilters('/logs?process=runner-2&instance=123%40host&level=error&search=panic')
    expect(result.current.filters).toEqual({
      process: 'runner-2',
      instance: '123@host',
      level: 'error',
      search: 'panic',
    })
  })

  it('setFilters 写回 URL：非空才落参数、没动过的参数原样保留', () => {
    const { result } = renderFilters('/logs?level=warn&foo=1')
    act(() => result.current.setFilters({ ...result.current.filters, process: 'api', level: 'error', search: '' }))

    const params = new URLSearchParams(result.current.search)
    expect(params.get('process')).toBe('api')
    expect(params.get('level')).toBe('error')
    // 空值不落 URL
    expect(params.has('search')).toBe(false)
    expect(params.has('instance')).toBe(false)
    // 不是筛选的参数原样保留
    expect(params.get('foo')).toBe('1')
  })

  it('resetFilters 清空全部筛选参数', () => {
    const { result } = renderFilters('/logs?process=api&instance=1%40h&level=info&search=x')
    act(() => result.current.resetFilters())
    expect(result.current.filters).toEqual({ process: '', instance: '', level: '', search: '' })
    expect(result.current.search).toBe('')
  })
})
