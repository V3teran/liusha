import { describe, expect, it } from 'vitest'
import { act, renderHook } from '@testing-library/react'
import { MemoryRouter, useLocation } from 'react-router-dom'
import type { ReactNode } from 'react'
import { useModelCallFilters } from './useModelCallFilters'

function renderFilters(initialEntry: string) {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <MemoryRouter initialEntries={[initialEntry]}>{children}</MemoryRouter>
  )
  return renderHook(
    () => ({ ...useModelCallFilters(), search: useLocation().search }),
    { wrapper },
  )
}

describe('useModelCallFilters', () => {
  it('只有搜索草稿时清空，不回第一页', () => {
    const { result } = renderFilters('/model-calls?page=3')
    act(() => result.current.resetFilters())
    expect(result.current.page).toBe(3)
  })

  // 清空必须清掉读写所用的同一个参数：清错了名字，搜索词继续生效、列表仍被过滤
  it('清空筛选同时清掉搜索词与范围', () => {
    const { result } = renderFilters('/model-calls?search=timeout&role=planner&task=t1&page=3')
    expect(result.current.query).toBe('timeout')

    act(() => result.current.resetFilters())

    expect(result.current.query).toBe('')
    expect(result.current.filters.role).toBe('')
    expect(result.current.filters.task).toBe('')
    expect(result.current.search).toBe('')
  })
})
