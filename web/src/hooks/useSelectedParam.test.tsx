import { act, renderHook } from '@testing-library/react'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import { SELECTED_PARAM, useSelectedParam } from './useSelectedParam'

// useSelectedParam 依赖 react-router 的 useSearchParams：包一层 MemoryRouter 驱动
// （initialEntries 经 inline wrapper 传入——renderHook 的 options 不会转发给自定义 wrapper）。
const renderWithRouter = (initialEntry = '/') =>
  renderHook(
    () => {
      const [selected, select] = useSelectedParam()
      const location = useLocation()
      return { selected, select, search: location.search }
    },
    {
      wrapper: ({ children }) => (
        <MemoryRouter initialEntries={[initialEntry]}>{children}</MemoryRouter>
      ),
    },
  )

describe('useSelectedParam URL 选中参数', () => {
  it('无参数时选中为空串；select 写入 ?selected=', () => {
    const { result } = renderWithRouter()

    expect(result.current.selected).toBe('')

    act(() => result.current.select('t1'))
    expect(result.current.selected).toBe('t1')
    expect(result.current.search).toBe(`?${SELECTED_PARAM}=t1`)
  })

  it('select 空串删除参数（关闭详情），其它参数原样保留', () => {
    const { result } = renderWithRouter('/?selected=t1&page=2')

    expect(result.current.selected).toBe('t1')
    act(() => result.current.select(''))
    expect(result.current.selected).toBe('')
    expect(result.current.search).toContain('page=2')
    expect(result.current.search).not.toContain('selected')
  })

  it('replace 与缺省都改写选中（历史写法由 react-router 保证，钩子只转发选项）', () => {
    const { result } = renderWithRouter('/?selected=a')

    expect(result.current.selected).toBe('a')
    act(() => result.current.select('b', { replace: true }))
    expect(result.current.selected).toBe('b')

    act(() => result.current.select('c'))
    expect(result.current.selected).toBe('c')
  })
})
