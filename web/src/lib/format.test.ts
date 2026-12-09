import { describe, expect, it, vi } from 'vitest'
import {
  clockTime,
  compactNumber,
  dateOnly,
  dayKey,
  dayLabel,
  fullTime,
  humanDuration,
  humanTokens,
  relativeTime,
  shortDateTime,
  clockDuration,
  shortDuration,
  shortTokens,
} from './format'

describe('format', () => {
  describe('clockTime', () => {
    it('格式化为时:分:秒', () => {
      expect(clockTime('2026-06-10T14:05:09Z')).toMatch(/^\d{2}:\d{2}:\d{2}$/)
    })
    it('无效日期返回空串', () => {
      expect(clockTime('not-a-date')).toBe('')
    })
  })

  describe('dateOnly', () => {
    it('格式化为 YYYY-MM-DD', () => {
      expect(dateOnly('2026-06-10T14:05:09Z')).toMatch(/^\d{4}-\d{2}-\d{2}$/)
    })
    it('空串返回空串', () => {
      expect(dateOnly('')).toBe('')
    })
  })

  describe('fullTime', () => {
    it('格式化为完整日期时间', () => {
      expect(fullTime('2026-06-10T14:05:09Z')).toMatch(/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/)
    })
    it('无效日期返回空串', () => {
      expect(fullTime('garbage')).toBe('')
    })
  })

  describe('humanDuration', () => {
    it('0 或负数返回 0秒', () => {
      expect(humanDuration(0)).toBe('0秒')
      expect(humanDuration(-100)).toBe('0秒')
    })
    it('小于 1 分钟显示秒（1 位小数）', () => {
      expect(humanDuration(5500)).toBe('5.5秒')
    })
    it('1 分钟以上显示分秒', () => {
      expect(humanDuration(65000)).toBe('1分5秒')
    })
    it('整分钟不显示 0 秒', () => {
      expect(humanDuration(60000)).toBe('1分')
    })
    it('1 小时以上显示时分', () => {
      expect(humanDuration(3600000 + 5 * 60000)).toBe('1时5分')
    })
    it('整点不显示 0 分', () => {
      expect(humanDuration(3600000)).toBe('1时')
    })
  })

  describe('humanTokens', () => {
    it('千分位分隔', () => {
      expect(humanTokens(1234567)).toBe('1,234,567')
    })
    it('0 或负数返回 0', () => {
      expect(humanTokens(0)).toBe('0')
      expect(humanTokens(-5)).toBe('0')
    })
  })

  describe('compactNumber', () => {
    it('大数字压缩为紧凑格式', () => {
      expect(compactNumber(5249357)).toMatch(/^5\.2\d?M$/)
      expect(compactNumber(12345)).toMatch(/^12\.\d+K$/)
    })
    it('0 或负数返回 0', () => {
      expect(compactNumber(0)).toBe('0')
      expect(compactNumber(-1)).toBe('0')
    })
  })

  describe('dayKey', () => {
    it('格式化为 YYYY-MM-DD', () => {
      expect(dayKey('2026-06-10T14:05:09Z')).toMatch(/^\d{4}-\d{2}-\d{2}$/)
    })
    it('空串返回空串', () => {
      expect(dayKey('')).toBe('')
    })
    it('无效日期返回空串', () => {
      expect(dayKey('nope')).toBe('')
    })
  })

  describe('dayLabel', () => {
    it('今天返回"今天"', () => {
      expect(dayLabel(new Date().toISOString())).toBe('今天')
    })
    it('昨天返回"昨天"', () => {
      expect(dayLabel(new Date(Date.now() - 86400000).toISOString())).toBe('昨天')
    })
    it('更早日期返回 ISO 日期（YYYY-MM-DD，无中文年月日）', () => {
      expect(dayLabel('2020-01-15T00:00:00Z')).toMatch(/^2020-01-1[45]$/)
    })
    it('空串返回空串', () => {
      expect(dayLabel('')).toBe('')
    })
  })

  describe('relativeTime', () => {
    it('刚刚发生返回"刚刚"', () => {
      expect(relativeTime(new Date().toISOString())).toBe('刚刚')
    })
    it('几分钟前返回"N分钟前"', () => {
      expect(relativeTime(new Date(Date.now() - 5 * 60000).toISOString())).toBe('5分钟前')
    })
    it('几小时前返回"N小时前"（同一天）', () => {
      vi.setSystemTime(new Date('2026-06-10T20:00:00Z'))
      expect(relativeTime('2026-06-10T18:00:00Z')).toBe('2小时前')
      vi.useRealTimers()
    })
    it('跨天返回日期标签', () => {
      vi.setSystemTime(new Date('2026-06-10T02:00:00Z'))
      expect(relativeTime('2026-06-09T02:00:00Z')).toBe('昨天')
      vi.useRealTimers()
    })
    it('空串返回空串', () => {
      expect(relativeTime('')).toBe('')
    })
  })
})

describe('shortDateTime', () => {
  it('MM-DD HH:MM（本地时区），无效输入为空串', () => {
    expect(shortDateTime('2026-11-14T06:49:30')).toBe('11-14 06:49')
    expect(shortDateTime('')).toBe('')
    expect(shortDateTime('not-a-date')).toBe('')
  })
})

describe('clockDuration', () => {
  it('任务墙钟耗时的写法：秒位恒两位、不带小数，整分也显示秒（走秒时宽度不跳）', () => {
    expect(clockDuration(9200)).toBe('9秒')
    expect(clockDuration(65000)).toBe('1分05秒')
    expect(clockDuration(60000)).toBe('1分00秒')
    expect(clockDuration(3_600_000 + 180_000 + 7000)).toBe('1时03分07秒')
  })

  it('负数按 0 算', () => {
    expect(clockDuration(-5)).toBe('0秒')
  })
})

// 卡片小标签：一轮推理与一次工具调用的耗时同一种写法，token 数同一种紧凑写法。
describe('shortDuration / shortTokens', () => {
  it('耗时按量级换单位', () => {
    expect(shortDuration(0)).toBe('0ms')
    expect(shortDuration(850)).toBe('850ms')
    expect(shortDuration(16400)).toBe('16.4s')
    expect(shortDuration(125000)).toBe('2m05s')
    expect(shortDuration(3780000)).toBe('1h03m')
  })

  it('token 数按千、百万缩写', () => {
    expect(shortTokens(0)).toBe('0')
    expect(shortTokens(850)).toBe('850')
    expect(shortTokens(15100)).toBe('15.1k')
    expect(shortTokens(2300000)).toBe('2.3M')
  })
})
