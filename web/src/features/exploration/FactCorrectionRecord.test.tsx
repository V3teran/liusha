import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import type { GraphNode } from '@/api/explorationgraph'
import { FactCorrectionRecord } from './FactCorrectionRecord'

const node = (id: string, over: Partial<GraphNode> = {}): GraphNode =>
  ({
    id, kind: 'observation', title: '', content: {}, metadata: {},
    ...over,
  }) as unknown as GraphNode

const stated = (id: string, statement: string, over: Partial<GraphNode> = {}): GraphNode =>
  node(id, { content: { statement }, ...over })

const corrected = (by: string, reason = '实际上有验证码，此前的结论不成立'): GraphNode =>
  stated('n1', '这个入口没有验证码', { fact_corrected: { by_observation: by, reason, at: '2026-12-27T08:00:00Z' } })

const basis = () => stated('n9', '重新观察：验证码在第三次尝试后出现')

describe('FactCorrectionRecord 事实的更正记录', () => {
  it('没有更正记录就不渲染', () => {
    const { container } = render(<FactCorrectionRecord node={node('n1')} />)
    expect(container).toBeEmptyDOMElement()
  })

  it('记录时间、被更正的理由、更正依据都在；依据给的是原文标题', () => {
    render(<FactCorrectionRecord node={corrected('n9')} corrector={basis()} onSelectNode={vi.fn()} />)
    expect(screen.getByText(/更正记录时间：/)).toBeInTheDocument()
    expect(screen.getByText('已被更正：实际上有验证码，此前的结论不成立')).toBeInTheDocument()
    expect(screen.getByText('更正依据：重新观察：验证码在第三次尝试后出现')).toBeInTheDocument()
  })

  it('图内（onSelectNode）：更正依据可点回它；原文只在打开的正是依据时才出现', async () => {
    const user = userEvent.setup()
    const onSelectNode = vi.fn()
    render(<FactCorrectionRecord node={corrected('n9')} corrector={basis()} onSelectNode={onSelectNode} />)
    expect(screen.queryByText(/原文：/)).not.toBeInTheDocument()
    await user.click(screen.getByText(/更正依据：/))
    expect(onSelectNode).toHaveBeenCalledWith('n9')
  })

  it('任务清单（nodeHref）：跳图上的链接', () => {
    render(
      <MemoryRouter>
        <FactCorrectionRecord node={corrected('n9')} corrector={basis()} nodeHref={(id) => `/exploration-graph?selected=${id}`} />
      </MemoryRouter>,
    )
    const links = screen.getAllByRole('link')
    expect(links.some((a) => a.getAttribute('href')?.includes('selected=n1'))).toBe(true)
    expect(links.some((a) => a.getAttribute('href')?.includes('selected=n9'))).toBe(true)
  })

  it('正打开依据节点时（reverse）只跳回原文，不再列依据', async () => {
    const user = userEvent.setup()
    const onSelectNode = vi.fn()
    render(<FactCorrectionRecord node={corrected('n9')} corrector={basis()} onSelectNode={onSelectNode} reverse />)
    expect(screen.getByText(/原文：/)).toBeInTheDocument()
    expect(screen.queryByText(/更正依据/)).not.toBeInTheDocument()
    await user.click(screen.getByText(/原文：/))
    expect(onSelectNode).toHaveBeenCalledWith('n1')
  })

  it('依据节点当前不可用（对不上编号）时如实交代', () => {
    render(<FactCorrectionRecord node={corrected('n-lost')} onSelectNode={vi.fn()} />)
    expect(screen.getByText('更正依据：n-lost（当前不可用）')).toBeInTheDocument()
  })

  it('理由缺失时写「未记录理由」', () => {
    render(<FactCorrectionRecord node={corrected('n9', '  ')} onSelectNode={vi.fn()} />)
    expect(screen.getByText('已被更正：未记录理由')).toBeInTheDocument()
  })
})
