import { act, renderHook } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import type { TaskFilters } from '@/api/types'
import { hasTaskFilter, useTaskFilters } from './useTaskFilters'

const render = (initialEntry = '/') =>
  renderHook(() => useTaskFilters(), {
    wrapper: ({ children }) => <MemoryRouter initialEntries={[initialEntry]}>{children}</MemoryRouter>,
  })

describe('useTaskFilters 任务列表的 URL 状态', () => {
  it('缺省：无筛选、第一页、默认页大小', () => {
    const { result } = render()
    expect(result.current.filters).toEqual({
      task: '', conversation: '', source: '', status: '', search: '', since: '', until: '',
    })
    expect(result.current.page).toBe(1)
  })

  it('URL 里的筛选与翻页能还原（刷新/分享链接/后退）', () => {
    const { result } = render('/?status=active&source=proxy&search=注入&page=2')
    expect(result.current.filters.status).toBe('active')
    expect(result.current.filters.source).toBe('proxy')
    expect(result.current.filters.search).toBe('注入')
    expect(result.current.page).toBe(2)
  })

  it('setFilters 写回 URL 并清 page；setPage 保留筛选', () => {
    const { result } = render('/?status=active&page=2')
    act(() => result.current.setFilters({ ...result.current.filters, status: 'completed' }))
    expect(result.current.filters.status).toBe('completed')
    expect(result.current.page).toBe(1) // 筛选写回自带回到第一页

    act(() => result.current.setPage(3))
    expect(result.current.page).toBe(3)
    expect(result.current.filters.status).toBe('completed') // 翻页不清筛选
  })

  it('hasTaskFilter：任一字段非空即为真，全空为假', () => {
    expect(hasTaskFilter({ task: '', conversation: '', source: '', status: '', search: '', since: '', until: '' } as TaskFilters)).toBe(false)
    expect(hasTaskFilter({ task: '', conversation: '', source: '', status: 'active', search: '', since: '', until: '' } as TaskFilters)).toBe(true)
  })
})
