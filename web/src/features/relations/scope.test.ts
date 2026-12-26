import { describe, expect, it } from 'vitest'
import { NO_SCOPE, scopeOf, scopeQuery } from './scope'

describe('scopeOf 落点范围', () => {
  it('对话优先（同一工作的两个入口）', () => {
    expect(scopeOf({ task: 't1', conversation: 'c1' })).toEqual({
      kind: 'conversation',
      id: 'c1',
    })
  })

  it('只有任务时按任务限定', () => {
    expect(scopeOf({ task: 't1' })).toEqual({ kind: 'task', id: 't1' })
  })

  it('都没有时为 null（全站视角）', () => {
    expect(scopeOf({})).toBeNull()
  })
})

describe('scopeQuery 范围查询串', () => {
  it('task 与 conversation 各成一对参数，值经转义', () => {
    expect(scopeQuery({ kind: 'task', id: 't1' })).toBe('task=t1')
    expect(scopeQuery({ kind: 'conversation', id: 'a b' })).toBe(
      'conversation=' + encodeURIComponent('a b'),
    )
  })
})

describe('NO_SCOPE 清除范围', () => {
  it('task 与 conversation 一并清空', () => {
    expect(NO_SCOPE).toEqual({ task: '', conversation: '' })
  })
})
