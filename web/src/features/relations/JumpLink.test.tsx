import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Bug } from 'lucide-react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { JumpLink } from './JumpLink'

function renderLink(over: Partial<Parameters<typeof JumpLink>[0]> = {}) {
  const props = {
    to: '/findings?task=t1',
    icon: Bug,
    size: 'md' as const,
    onClick: vi.fn(),
    children: '发现',
    ...over,
  }
  render(
    <MemoryRouter>
      <JumpLink {...props} />
    </MemoryRouter>,
  )
  return props
}

describe('JumpLink', () => {
  it('渲染为指向目的地的链接，图标与文本都在', () => {
    renderLink()
    const link = screen.getByRole('link', { name: '发现' })
    expect(link.getAttribute('href')).toBe('/findings?task=t1')
    // 图标是装饰：可访问名只来自文本，图标本身不播报
    expect(link.querySelector('svg')).toBeTruthy()
  })

  it('点击先回调 onClick（抽屉用它收起自己），再交给路由', async () => {
    const user = userEvent.setup()
    const props = renderLink()
    await user.click(screen.getByRole('link', { name: '发现' }))
    expect(props.onClick).toHaveBeenCalledTimes(1)
  })

  it('紧凑尺寸 sm 与常规 md 各有各的排布', () => {
    const { unmount } = render(
      <MemoryRouter>
        <JumpLink to="/findings" icon={Bug} size="md">
          发现
        </JumpLink>
      </MemoryRouter>,
    )
    const md = screen.getByRole('link', { name: '发现' })
    expect(md.className).toContain('px-3')
    unmount()
    renderLink({ size: 'sm' })
    const sm = screen.getByRole('link', { name: '发现' })
    expect(sm.className).toContain('px-2')
    expect(sm.className).not.toContain('px-3')
  })

  it('不传 onClick 时点击只走链接本身', async () => {
    const user = userEvent.setup()
    renderLink({ onClick: undefined })
    await user.click(screen.getByRole('link', { name: '发现' }))
    // 不抛错即通过（路由由 MemoryRouter 承接）
  })
})
