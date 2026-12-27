import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { Markdown } from './Markdown'

describe('Markdown 共享的富文本渲染', () => {
  it('标题与段落渲染成富文本（经 DOMPurify 消毒）', () => {
    const { container } = render(<Markdown content={'# 标题\n\n正文一段'} />)
    expect(container.querySelector('h1')?.textContent).toBe('标题')
    expect(screen.getByText('正文一段').tagName).toBe('P')
  })

  it('站内锚点（# 开头）交给 onFollow，不交给浏览器导航', async () => {
    const user = userEvent.setup()
    const onFollow = vi.fn()
    render(<Markdown content={'[跳到出处](#m42)'} onFollow={onFollow} />)
    await user.click(screen.getByText('跳到出处'))
    expect(onFollow).toHaveBeenCalledWith('#m42')
  })

  it('没有 onFollow 时站内锚点交给浏览器（href 原样在链接上）', () => {
    render(<Markdown content={'[跳到出处](#m42)'} />)
    expect(screen.getByText('跳到出处').closest('a')?.getAttribute('href')).toBe('#m42')
  })

  it('正文里的 HTML 被消毒，脚本不执行', () => {
    const { container } = render(<Markdown content={'<script>window.__xss=1</script>正文'} />)
    expect(container.querySelector('script')).toBeNull()
  })
})
