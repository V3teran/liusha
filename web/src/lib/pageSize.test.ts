import { describe, expect, it } from 'vitest'
import { DEFAULT_PAGE_SIZE, PAGE_SIZE_OPTIONS } from './pageSize'

describe('分页大小候选', () => {
  it('三档：10/50/100，默认 50', () => {
    expect(PAGE_SIZE_OPTIONS).toEqual([10, 50, 100])
    expect(DEFAULT_PAGE_SIZE).toBe(50)
  })

  it('严格升序且不重复（下拉顺序依赖）', () => {
    const [a, b, c] = PAGE_SIZE_OPTIONS
    expect(a).toBeLessThan(b)
    expect(b).toBeLessThan(c)
  })
})
