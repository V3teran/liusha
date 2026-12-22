import { describe, expect, it } from 'vitest'
import { anchorSeq, isMessageAnchor, linkCitations } from './citations'

describe('linkCitations', () => {
  const names = new Map<number, string>([[18, '执行者'], [4, 'alice[ops]']])

  it('把出处标注换成指向原消息的链接，作者名里的方括号换成全角', () => {
    expect(linkCitations('导出 126 条。〔#18〕', (seq) => names.get(seq))).toBe(`导出 126 条。[［执行者］](#msg-18 '定位到出处')`)
    expect(linkCitations('〔#4〕', (seq) => names.get(seq))).toBe(`[［alice［ops］］](#msg-4 '定位到出处')`)
  })

  it('认不出的序号原样留着；没有标注时不改动正文', () => {
    expect(linkCitations('〔#7〕', () => undefined)).toBe('〔#7〕')
    expect(linkCitations('没有出处的回答。', (seq) => names.get(seq))).toBe('没有出处的回答。')
  })

  it('锚点只认自己的写法', () => {
    expect(isMessageAnchor('#msg-12')).toBe(true)
    expect(anchorSeq('#msg-12')).toBe(12)
    expect(isMessageAnchor('#section')).toBe(false)
    expect(isMessageAnchor('https://example/#msg-12')).toBe(false)
  })
})
