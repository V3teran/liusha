import { render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { PageHeader } from './PageHeader'

it('浏览器标签跟随页面标题，切换后不保留上一个标题', () => {
  document.title = 'liusha'
  const { rerender, unmount } = render(<PageHeader title="概览" />)
  expect(document.title).toBe('概览 · liusha')
  rerender(<PageHeader title="工作群" />)
  expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('工作群')
  expect(document.title).toBe('工作群 · liusha')
  expect(document.querySelectorAll('title')).toHaveLength(1)
  unmount()
  expect(document.title).toBe('liusha')
})
