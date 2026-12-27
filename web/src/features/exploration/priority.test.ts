import { describe, expect, it } from 'vitest'
import { priorityMeta, PRIORITY_META } from './priority'

describe('priorityMeta 优先级的展示', () => {
  it('五个已知优先级各有代号与中文名', () => {
    expect(PRIORITY_META.critical).toEqual({ code: 'P0', label: '关键' })
    expect(PRIORITY_META.info).toEqual({ code: 'P4', label: '信息' })
    expect(priorityMeta('high')).toEqual({ code: 'P1', label: '高' })
  })

  it('未知的值返回 undefined，调用方决定是否展示（不给编一个）', () => {
    expect(priorityMeta('blocker')).toBeUndefined()
    expect(priorityMeta(undefined)).toBeUndefined()
    expect(priorityMeta('')).toBeUndefined()
  })
})
