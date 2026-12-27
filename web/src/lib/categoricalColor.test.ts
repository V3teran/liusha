import { describe, expect, it } from 'vitest'
import { catColor, catSoft } from './categoricalColor'

describe('categoricalColor 分类色', () => {
  it('本色是 design-tokens 的 --cat-* 引用', () => {
    expect(catColor('violet')).toBe('var(--cat-violet)')
    expect(catColor('emerald')).toBe('var(--cat-emerald)')
    expect(catColor('neutral')).toBe('var(--cat-neutral)')
  })

  it('淡底是 14% color-mix 混面板底（徽章/头像底，AA 口径）', () => {
    expect(catSoft('sky')).toBe('color-mix(in srgb, var(--cat-sky) 14%, var(--surface))')
  })
})
