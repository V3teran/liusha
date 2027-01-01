import { act, renderHook } from '@testing-library/react'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { SEARCH_DEBOUNCE_MS, useSearchDraft } from './useDebouncedSearch'
import { useUrlFilterFields, useUrlPageState } from './useUrlPageState'

const renderPage = (initialEntry = '/') =>
  renderHook(
    () => {
      const s = useUrlPageState()
      const location = useLocation()
      return { ...s, search: location.search }
    },
    {
      wrapper: ({ children }) => (
        <MemoryRouter initialEntries={[initialEntry]}>{children}</MemoryRouter>
      ),
    },
  )

describe('useUrlPageState URL 分页状态', () => {
  it('缺省 page=1、size=白名单默认；非法值回退缺省', () => {
    const { result } = renderPage()
    expect(result.current.page).toBe(1)

    const bad = renderPage('/?page=abc&size=7')
    expect(bad.result.current.page).toBe(1)
    expect(bad.result.current.size).toBe(50) // 非白名单值回退默认 50
  })

  it('setPage：>1 写入参数，1 删除（干净 URL）', () => {
    const { result } = renderPage()

    act(() => result.current.setPage(3))
    expect(result.current.search).toContain('page=3')

    act(() => result.current.setPage(1))
    expect(result.current.search).not.toContain('page')
  })

  it('setSize 换每页条数回到第一页；设回默认删除参数', () => {
    const { result } = renderPage('/?page=3&size=20')

    act(() => result.current.setSize(100))
    expect(result.current.search).toContain('size=100')
    expect(result.current.search).not.toContain('page=') // 换每页条数回到第一页

    act(() => result.current.setSize(50))
    expect(result.current.search).not.toContain('size=') // 默认值（50）不占参数
  })
})

const renderFilters = (initialEntry: string) =>
  renderHook(
    () => {
      const s = useUrlFilterFields({ search: 'search', source: 'source' })
      const location = useLocation()
      return { ...s, search: location.search }
    },
    {
      wrapper: ({ children }) => (
        <MemoryRouter initialEntries={[initialEntry]}>{children}</MemoryRouter>
      ),
    },
  )

describe('useUrlFilterFields URL 筛选字段组', () => {
  it('filters 从 URL 读、setFilters 写回并清除 page', () => {
    const { result } = renderFilters('/?page=2&search=注入&source=proxy')

    expect(result.current.filters).toEqual({ search: '注入', source: 'proxy' })

    act(() => result.current.setFilters({ search: '扫描' }))
    expect(result.current.search).toContain('search=' + encodeURIComponent('扫描'))
    expect(result.current.search).not.toContain('page=') // 筛选写回自带回到第一页
    expect(result.current.search).not.toContain('source=') // 未提及的字段按空串删除（提交完整筛选集）
  })

  it('只有搜索草稿时清空，不改页码或新增导航，防抖到期也不写回', ({ onTestFinished }) => {
    vi.useFakeTimers()
    onTestFinished(() => { vi.useRealTimers() })
    const { result } = renderHook(() => {
      const { filters, setFilters, resetFilters } = useUrlFilterFields({ search: 'search' })
      const search = useSearchDraft(filters.search, (next) => setFilters({ search: next }, { replace: true }))
      return { search, resetFilters, location: useLocation() }
    }, {
      wrapper: ({ children }) => <MemoryRouter initialEntries={['/?page=3&size=100&selected=a']}>{children}</MemoryRouter>,
    })
    const before = result.current.location
    act(() => result.current.search.setDraft('草稿'))
    act(() => vi.advanceTimersByTime(SEARCH_DEBOUNCE_MS - 1))
    act(() => {
      result.current.search.reset()
      result.current.resetFilters()
    })
    act(() => vi.advanceTimersByTime(SEARCH_DEBOUNCE_MS))
    expect(result.current.search.draft).toBe('')
    expect(result.current.location).toEqual(before)
  })

  it('空串删除参数；resetFilters 清空全部与 page', () => {
    const { result } = renderFilters('/?search=x&source=direct')

    act(() => result.current.setFilters({ search: '', source: 'direct' }))
    expect(result.current.search).not.toContain('search=')
    expect(result.current.search).toContain('source=direct')

    act(() => result.current.resetFilters())
    expect(result.current.search).toBe('')
  })
})
