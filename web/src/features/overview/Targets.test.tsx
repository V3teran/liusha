import { render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import type { OverviewTarget } from '@/api/overview'
import { Targets } from './Targets'

function target(over: Partial<OverviewTarget> = {}): OverviewTarget {
  return {
    host: 'target.local',
    tasks: 4,
    active_tasks: 1,
    open: { high: 2 },
    findings: 5,
    last_activity_at: new Date().toISOString(), // 刚刚：相对时间稳定为「刚刚」
    ...over,
  }
}

const renderPanel = (targets: OverviewTarget[]) =>
  render(
    <MemoryRouter>
      <Targets targets={targets} />
    </MemoryRouter>,
  )

describe('Targets 目标汇总', () => {
  it('还没有目标时只给空态', () => {
    renderPanel([])
    expect(screen.getByText('下发带目标地址的任务后，这里按目标汇总任务与发现。')).toBeInTheDocument()
    expect(screen.queryByRole('table')).toBeNull()
  })

  it('每个目标一行：待处理分级的量、发现数、任务数与进行中', () => {
    renderPanel([target()])
    const list = screen.getByRole('region', { name: '目标列表' })
    expect(within(list).getByRole('cell', { name: 'target.local' })).toBeInTheDocument()
    expect(within(list).getByText('高危 2')).toBeInTheDocument()
    expect(within(list).getByRole('cell', { name: '5' })).toBeInTheDocument()
    expect(within(list).getByText('1 进行中')).toBeInTheDocument()
    expect(within(list).getByText('刚刚')).toBeInTheDocument()
  })

  it('没有待处理的发现显示「无」，没有在跑的任务不带「进行中」', () => {
    renderPanel([target({ open: {}, active_tasks: 0 })])
    const list = screen.getByRole('region', { name: '目标列表' })
    expect(within(list).getByText('无')).toBeInTheDocument()
    expect(within(list).queryByText(/进行中/)).toBeNull()
  })

  it('去处恒有任务；有发现才多一个发现', () => {
    const first = renderPanel([target()])
    expect(within(first.container).getByRole('link', { name: '任务' })).toHaveAttribute('href', '/tasks?search=target.local')
    expect(within(first.container).getByRole('link', { name: '发现' })).toHaveAttribute('href', '/findings?search=target.local')

    const second = renderPanel([target({ host: 'quiet.local', findings: 0 })])
    expect(within(second.container).getByRole('link', { name: '任务' })).toHaveAttribute('href', '/tasks?search=quiet.local')
    expect(within(second.container).queryByRole('link', { name: '发现' })).toBeNull()
  })
})
