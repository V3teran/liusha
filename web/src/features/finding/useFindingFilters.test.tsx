import { act, renderHook } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import { useFindingFilters } from './useFindingFilters'

const render = (initialEntry = '/') =>
  renderHook(() => useFindingFilters(), {
    wrapper: ({ children }) => <MemoryRouter initialEntries={[initialEntry]}>{children}</MemoryRouter>,
  })

const EMPTY = { task: '', conversation: '', host: '', severity: '', class: '', status: '', source: '', search: '' }

describe('useFindingFilters 台账筛选的 URL 状态', () => {
  it('缺省：筛选全空、第一页、默认每页 50 条', () => {
    const { result } = render()
    expect(result.current.filters).toEqual(EMPTY)
    expect(result.current.page).toBe(1)
    expect(result.current.size).toBe(50)
  })

  it('URL 里的筛选、翻页与每页条数都能还原（刷新/分享链接/后退）', () => {
    const { result } = render('/?task=t-1&conversation=c-1&host=a.local&severity=high&class=sqli&status=open&source=proxy&search=注入&page=3&size=100')
    expect(result.current.filters).toEqual({
      task: 't-1', conversation: 'c-1', host: 'a.local', severity: 'high', class: 'sqli', status: 'open', source: 'proxy', search: '注入',
    })
    expect(result.current.page).toBe(3)
    expect(result.current.size).toBe(100)
  })

  it('越界的值落回安全缺省：页码不是正数算第一页，每页条数不在候选里算默认', () => {
    const { result } = render('/?page=0&size=33')
    expect(result.current.page).toBe(1)
    expect(result.current.size).toBe(50)
  })

  it('setFilters 写回筛选并自带回到第一页', () => {
    const { result } = render('/?severity=high&page=3')
    act(() => result.current.setFilters({ ...result.current.filters, severity: 'low' }))
    expect(result.current.filters.severity).toBe('low')
    expect(result.current.page).toBe(1)
  })

  it('把某个筛选设成空串就是清掉它，其余筛选不受牵连', () => {
    const { result } = render('/?severity=high&search=注入')
    act(() => result.current.setFilters({ ...result.current.filters, search: '' }))
    expect(result.current.filters).toEqual({ ...EMPTY, severity: 'high' })
  })

  it('resetFilters 一次清掉全部筛选与页码，每页条数是另一档不受牵连', () => {
    const { result } = render('/?severity=high&status=open&page=4&size=100')
    act(() => result.current.resetFilters())
    expect(result.current.filters).toEqual(EMPTY)
    expect(result.current.page).toBe(1)
    expect(result.current.size).toBe(100)
  })

  it('setPage 翻页不清筛选，回到第一页也算一页', () => {
    const { result } = render('/?severity=high&page=1')
    act(() => result.current.setPage(2))
    expect(result.current.page).toBe(2)
    expect(result.current.filters.severity).toBe('high')
    act(() => result.current.setPage(1))
    expect(result.current.page).toBe(1)
  })

  it('setSize 换每页条数时回到第一页', () => {
    const { result } = render('/?page=3&size=10')
    act(() => result.current.setSize(100))
    expect(result.current.size).toBe(100)
    expect(result.current.page).toBe(1)
    act(() => result.current.setSize(50))
    expect(result.current.size).toBe(50)
    expect(result.current.page).toBe(1)
  })
})
