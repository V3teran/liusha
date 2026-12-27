import { describe, expect, it } from 'vitest'
import { byteLength, cn } from './utils'

describe('cn 类名合并', () => {
  it('拼接多段并让 tail-merge 去掉冲突的后者', () => {
    expect(cn('px-2', 'px-4')).toBe('px-4')
    expect(cn('text-sm', false && 'hidden', 'mt-1')).toBe('text-sm mt-1')
  })
})

describe('byteLength UTF-8 字节长度', () => {
  it('ASCII 按字符数计', () => {
    expect(byteLength('abc')).toBe(3)
  })

  it('CJK 每字 3 字节（与后端 bcrypt 字节口径一致，否则前端放行后端拒绝）', () => {
    expect(byteLength('中文')).toBe(6)
    expect(byteLength('a中b文')).toBe(8)
  })

  it('emoji 每字 4 字节（超 bcrypt 72 字节上限的常见来源）', () => {
    expect(byteLength('😀')).toBe(4)
    expect(byteLength('😀'.repeat(18))).toBe(72)
  })
})
