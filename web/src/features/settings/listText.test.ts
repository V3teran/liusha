import { describe, expect, it } from 'vitest'
import { linesToList, listToLines, codesToText, textToCodes } from './listText'

describe('listText 双向转换', () => {
  it('listToLines 每项一行', () => {
    expect(listToLines(['a', 'b'])).toBe('a\nb')
    expect(listToLines([])).toBe('')
  })

  it('linesToList 去空白与空行', () => {
    expect(linesToList('a\n  b  \n\n c\n')).toEqual(['a', 'b', 'c'])
    expect(linesToList('   \n\n')).toEqual([])
  })

  it('codesToText 逗号分隔', () => {
    expect(codesToText([204, 304])).toBe('204, 304')
    expect(codesToText([])).toBe('')
  })

  it('textToCodes 支持逗号/空白混合与清空', () => {
    expect(textToCodes('100, 304 599, ')).toEqual([100, 304, 599])
    expect(textToCodes('  ')).toEqual([])
  })

  it.each(['abc', '-1', '0', '99', '600', '2e2', '200.0', '0200'])('含 %s 时整份状态码无效', (token) => {
    expect(textToCodes(`204, ${token}, 302`)).toBeNull()
  })
})
