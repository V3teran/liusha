import { describe, expect, it } from 'vitest'
import { severityEntries, severityRank } from './severity'

describe('severityRank', () => {
  it('按威胁等级排序：critical 最前，未知最后', () => {
    expect(severityRank('critical')).toBe(0)
    expect(severityRank('high')).toBe(1)
    expect(severityRank('medium')).toBe(2)
    expect(severityRank('low')).toBe(3)
    expect(severityRank('info')).toBe(4)
    expect(severityRank('unknown')).toBe(5)
  })

  it('大小写不敏感', () => {
    expect(severityRank('CRITICAL')).toBe(0)
    expect(severityRank('High')).toBe(1)
  })
})

describe('severityEntries', () => {
  it('只留不为 0 的档，按严重程度从高到低，不看数据里键的先后', () => {
    expect(severityEntries({ low: 2, info: 1, critical: 0, high: 3 })).toEqual([
      ['high', 3],
      ['low', 2],
      ['info', 1],
    ])
  })

  it('缺键按 0 算；全为 0 得空表', () => {
    expect(severityEntries({ critical: 1 })).toEqual([['critical', 1]])
    expect(severityEntries({ high: 0, medium: 0 })).toEqual([])
    expect(severityEntries({})).toEqual([])
  })
})
