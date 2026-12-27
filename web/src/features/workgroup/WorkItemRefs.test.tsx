import { describe, expect, it } from 'vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { kindProfile } from '@/features/exploration/kindTheme'
import type { RoundSubject, WorkItemRef } from '@/api/types'
import { RoundSubjectChip, WorkItemRefChips } from './WorkItemRefs'

const ref = (over: Partial<WorkItemRef> = {}): WorkItemRef => ({
  node_id: 'n-1',
  kind: 'action',
  title: '删除临时目录',
  ...over,
})

const renderChips = (ui: React.ReactNode) => render(<MemoryRouter>{ui}</MemoryRouter>)

// jsdom 把内联颜色规范成 rgb() 形式，断言前同样换算
const rgb = (hex: string) => {
  const n = Number.parseInt(hex.slice(1), 16)
  return `rgb(${(n >> 16) & 255}, ${(n >> 8) & 255}, ${n & 255})`
}

describe('工作项引用芯片', () => {
  it('没有引用（或缺省）什么都不渲染', () => {
    const { container } = renderChips(<WorkItemRefChips conversationId="c-1" />)
    expect(container).toBeEmptyDOMElement()
    renderChips(<WorkItemRefChips refs={[]} conversationId="c-1" />)
    expect(container).toBeEmptyDOMElement()
  })

  it('每条引用一枚芯片：类别名、标题，点开是探索图上那个节点', () => {
    renderChips(<WorkItemRefChips refs={[ref()]} conversationId="c-1" />)
    const chip = screen.getByRole('link')
    expect(chip.textContent).toContain('动作')
    expect(chip.textContent).toContain('删除临时目录')
    expect(chip.getAttribute('title')).toBe('在探索图中打开：删除临时目录')
    expect(chip.getAttribute('href')).toBe('/exploration-graph?conversation=c-1&selected=n-1')
  })

  it('假设按假设叫，图标与颜色跟观察走', () => {
    renderChips(<WorkItemRefChips refs={[ref({ node_id: 'n-2', kind: 'hypothesis', title: '目录里还有测试文件' })]} conversationId="c-1" />)
    const chip = screen.getByRole('link')
    expect(chip.textContent).toContain('假设')
    const label = screen.getByText('假设')
    expect(label.style.color).toBe(rgb(kindProfile('observation').accent))
  })

  it('引用那一刻没有标题的写（无标题），不空着', () => {
    renderChips(<WorkItemRefChips refs={[ref({ title: '' })]} conversationId="c-1" />)
    expect(screen.getByRole('link').textContent).toContain('（无标题）')
  })

  it('一轮的归属芯片：没有归属（或缺 id）不渲染', () => {
    const { container } = renderChips(<RoundSubjectChip conversationId="c-1" />)
    expect(container).toBeEmptyDOMElement()
    renderChips(<RoundSubjectChip subject={{ kind: 'action', id: '', title: 'x' }} conversationId="c-1" />)
    expect(container).toBeEmptyDOMElement()
  })

  it('一轮的归属写成通向图上那个节点的链接；没有标题写明看的是哪一轮', () => {
    const subject: RoundSubject = { kind: 'hypothesis', id: 'n-9', title: '目录里还有测试文件' }
    renderChips(<RoundSubjectChip subject={subject} conversationId="c-7" />)
    const chip = screen.getByRole('link')
    expect(chip.getAttribute('href')).toBe('/exploration-graph?conversation=c-7&selected=n-9')
    expect(chip.textContent).toContain('目录里还有测试文件')

    renderChips(<RoundSubjectChip subject={{ kind: 'action', id: 'n-10' }} conversationId="c-7" />)
    expect(screen.getAllByRole('link')[1].textContent).toContain('查看这一轮在做的事')
  })
})
