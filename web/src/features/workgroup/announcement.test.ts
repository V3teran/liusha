import { describe, expect, it } from 'vitest'
import { announcementItems, announcementText } from './announcement'

// 公告一条一行；空行不算条，每条首尾的空白去掉，条中间的空白不动。
describe('群公告分条', () => {
  const text = '  所有公开报告使用中文。  \n\n不确定的内容明确标注。\n 公开消息中不得出现 敏感信息。 '

  it('正文读成一条一条', () => {
    expect(announcementItems(text)).toEqual([
      '所有公开报告使用中文。',
      '不确定的内容明确标注。',
      '公开消息中不得出现 敏感信息。',
    ])
    expect(announcementItems('')).toEqual([])
  })

  it('草稿合成正文：一条一行，只有空白的条丢掉', () => {
    expect(announcementText(['先说结论。', '   ', '', ' 再说依据。'])).toBe('先说结论。\n再说依据。')
    expect(announcementText(['', '  '])).toBe('')
  })

  it('读出来再合回去就是服务端整理过的正文', () => {
    expect(announcementText(announcementItems(text))).toBe(
      '所有公开报告使用中文。\n不确定的内容明确标注。\n公开消息中不得出现 敏感信息。',
    )
  })
})
