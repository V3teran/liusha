import { describe, expect, it } from 'vitest'
import { cronHuman } from './cron'

describe('cronHuman 人话预览', () => {
  it('每天：分 时 与三个 *', () => {
    expect(cronHuman('30 8 * * *')).toBe('每天 08:30')
  })

  it('每周：周字段是数字（7 与 0 同义）', () => {
    expect(cronHuman('0 9 * * 1')).toBe('每周一 09:00')
    expect(cronHuman('15 21 * * 0')).toBe('每周日 21:15')
    expect(cronHuman('0 6 * * 7')).toBe('每周日 06:00')
  })

  it('每月：日字段是数字', () => {
    expect(cronHuman('5 0 1 * *')).toBe('每月 1 日 00:05')
  })

  it('补零：分钟与时各补两位', () => {
    expect(cronHuman('5 6 * * *')).toBe('每天 06:05')
  })

  it('分或时非数字原样展示', () => {
    expect(cronHuman('*/5 * * * *')).toBe('*/5 * * * *')
    expect(cronHuman('0 9-18 * * *')).toBe('0 9-18 * * *')
  })

  it('段数不对判无效（含空白串）', () => {
    expect(cronHuman('* * * *')).toBe('无效表达式')
    expect(cronHuman('')).toBe('无效表达式')
    expect(cronHuman('  ')).toBe('无效表达式')
  })

  it('多空白分隔也能解析', () => {
    expect(cronHuman('30  8   * * *')).toBe('每天 08:30')
  })

  it('其余复杂形态原样展示', () => {
    expect(cronHuman('0 9 1,15 * 1')).toBe('0 9 1,15 * 1')
  })
})
