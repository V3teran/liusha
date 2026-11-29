import { describe, expect, it } from 'vitest'

// 悬停才显现的次要操作（复制、删除、添加、行菜单）只有一种写法：所在范围标 hover-reveal-scope，
// 操作本身标 hover-reveal（index.css 定义）。原语在能悬停的设备上平时隐藏，范围悬停或其中任一元素
// 获得焦点时显现；触屏设备始终可见。
// 此前各处自己拼 opacity-0 + group-hover：有三种写法，其中五处键盘聚焦到按钮时它仍是透明的，
// 所有写法在触屏上都永远看不见。这里按源码守住，不让临时写法回流。

const sources = import.meta.glob('/src/**/*.tsx', { query: '?raw', import: 'default', eager: true }) as Record<
  string,
  string
>
const files = Object.entries(sources).filter(([path]) => !path.endsWith('.test.tsx'))

describe('悬停显现只有一种写法', () => {
  it('不在使用点用 group-hover / group-focus-within / focus 拼「平时透明、悬停显现」', () => {
    const adHoc = /\b(group-hover|group-focus-within|focus|focus-visible)(\/[\w-]+)?:opacity-100\b/g
    const bad = files.flatMap(([path, src]) => [...src.matchAll(adHoc)].map((m) => `${path}: ${m[0]}`))
    expect(bad).toEqual([])
  })
})
