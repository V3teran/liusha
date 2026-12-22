import { describe, expect, it } from 'vitest'
import { insertMention, matchesQuery, mentionTrigger } from './mentionTrigger'

describe('mentionTrigger', () => {
  it('末尾刚打的「@」是一处正在输入的点名，查询串为空', () => {
    expect(mentionTrigger('@')).toEqual({ start: 0, end: 1, query: '' })
    expect(mentionTrigger('请复核 @')).toEqual({ start: 4, end: 5, query: '' })
  })

  // 中文句子里的「@」前面多半不是空白：「@」前是汉字、标点都算点名，否则中文里几乎敲不出选择器。
  it('紧跟在汉字、标点后面的「@」也是点名；「@」之后打的字是查询串', () => {
    expect(mentionTrigger('请@规划')).toEqual({ start: 1, end: 4, query: '规划' })
    expect(mentionTrigger('好了，@执')).toEqual({ start: 3, end: 5, query: '执' })
    expect(mentionTrigger('@所有人 ')).toBeNull()
  })

  it('邮箱、账号里的「@」不是点名', () => {
    for (const text of ['a@b.com', '联系 dev+ops@example.com', 'user_name@host']) {
      expect(mentionTrigger(text)).toBeNull()
    }
  })

  it('「@」之后一出现空白，这处点名就结束了', () => {
    expect(mentionTrigger('请@规划者 看一下')).toBeNull()
    expect(mentionTrigger('@规划者\n下一行')).toBeNull()
  })

  it('只看光标之前：光标停在一处点名之后时，前面的「@」不再触发', () => {
    expect(mentionTrigger('请@规划者 看一下', 5)).toEqual({ start: 1, end: 5, query: '规划者' })
    expect(mentionTrigger('请@规划者 看一下', 6)).toBeNull()
    expect(mentionTrigger('请@规划者 看一下', 9)).toBeNull()
    expect(mentionTrigger('没有点名')).toBeNull()
    expect(mentionTrigger('', 0)).toBeNull()
  })

  it('在光标处插入「@」，光标停在它后面；前面是邮箱、账号里的字符时先补一个空格', () => {
    expect(insertMention('', 0)).toEqual({ text: '@', caret: 1, trigger: { start: 0, end: 1, query: '' } })
    expect(insertMention('请 看一下', 2)).toEqual({ text: '请 @看一下', caret: 3, trigger: { start: 2, end: 3, query: '' } })
    expect(insertMention('hello', 5)).toEqual({ text: 'hello @', caret: 7, trigger: { start: 6, end: 7, query: '' } })
    // 插进去的「@」一定是一处点名
    const inserted = insertMention('a', 1)
    expect(mentionTrigger(inserted.text, inserted.caret)).toEqual(inserted.trigger)
  })

  it('查询串按名字包含、代码前缀对成员；空查询串对得上所有人', () => {
    const planner = { code: 'planner', name: '规划者' }
    expect(matchesQuery(planner, '')).toBe(true)
    expect(matchesQuery(planner, '规划')).toBe(true)
    expect(matchesQuery(planner, '划者')).toBe(true)
    expect(matchesQuery(planner, 'PLAN')).toBe(true)
    expect(matchesQuery(planner, '执行')).toBe(false)
    expect(matchesQuery(planner, 'lann')).toBe(false)
  })
})
