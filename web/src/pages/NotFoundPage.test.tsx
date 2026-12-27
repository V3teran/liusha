import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import { NotFoundPage } from './NotFoundPage'

// 兜底页：保留应用外壳，给出明确的返回入口与出错的路径。
describe('NotFoundPage', () => {
  it('渲染「页面不存在」、当前路径与返回任务列表入口', () => {
    render(
      <MemoryRouter initialEntries={['/no/such/route']}>
        <NotFoundPage />
      </MemoryRouter>,
    )

    expect(screen.getByText('页面不存在')).toBeInTheDocument()
    expect(screen.getByText('/no/such/route')).toBeInTheDocument()
    const link = screen.getByRole('link', { name: '返回任务列表' })
    expect(link).toHaveAttribute('href', '/tasks')
  })
})
