import { render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import type { SeverityCounts } from '@/api/overview'
import { OpenFindings } from './OpenFindings'

const renderPanel = (open: SeverityCounts) =>
  render(
    <MemoryRouter>
      <OpenFindings open={open} />
    </MemoryRouter>,
  )

describe('OpenFindings 待处理发现', () => {
  it('没有待处理的发现时只给空态，不列任何级别', () => {
    renderPanel({})
    expect(screen.getByText('没有待处理的发现。')).toBeInTheDocument()
    expect(within(screen.getByRole('region', { name: '待处理发现' })).queryByRole('link', { name: /条/ })).toBeNull()
  })

  it('总数与逐级的量都给出来，数量为零的级别不列', () => {
    renderPanel({ critical: 1, high: 2, medium: 0, low: 3 })
    const panel = screen.getByRole('region', { name: '待处理发现' })
    expect(panel.textContent).toContain('6')
    expect(within(panel).getByRole('link', { name: '严重 1 条' })).toHaveAttribute('href', '/findings?status=open&severity=critical')
    expect(within(panel).getByRole('link', { name: '高危 2 条' })).toHaveAttribute('href', '/findings?status=open&severity=high')
    expect(within(panel).getByRole('link', { name: '低危 3 条' })).toHaveAttribute('href', '/findings?status=open&severity=low')
    expect(within(panel).queryByRole('link', { name: '中危 0 条' })).toBeNull()
  })

  it('级别按严重程度从高到低排，右上角去全部待处理', () => {
    renderPanel({ low: 3, critical: 1, high: 2 })
    const panel = screen.getByRole('region', { name: '待处理发现' })
    const links = within(panel).getAllByRole('link')
    expect(links[0].textContent).toContain('全部待处理')
    expect(links[0]).toHaveAttribute('href', '/findings?status=open')
    const names = links.slice(1).map((l) => l.getAttribute('aria-label'))
    expect(names).toEqual(['严重 1 条', '高危 2 条', '低危 3 条'])
  })
})
