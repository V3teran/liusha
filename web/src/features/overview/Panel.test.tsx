import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import { Panel, PanelEmpty, PanelLink } from './Panel'

describe('Panel 概览区块', () => {
  it('标题即区块的可访问名，量与内容不混进去', () => {
    render(
      <Panel title="待处理发现" meta="6 条">
        <p>内容</p>
      </Panel>,
    )
    expect(screen.getByRole('region', { name: '待处理发现' })).toBeInTheDocument()
    // 量显示在标题旁，但可访问名只是标题
    expect(screen.getByText('6 条')).toBeInTheDocument()
    expect(screen.getByText('内容')).toBeInTheDocument()
  })

  it('右上角的去处是一个链接，指向承载完整数据的页面', () => {
    render(
      <MemoryRouter>
        <Panel title="目标" action={<PanelLink to="/tasks">全部任务</PanelLink>}>
          <p>内容</p>
        </Panel>
      </MemoryRouter>,
    )
    expect(screen.getByRole('link', { name: '全部任务' })).toHaveAttribute('href', '/tasks')
  })

  it('空态只占一行说明，不比有数据的区块更显眼', () => {
    render(
      <Panel title="目标">
        <PanelEmpty>下发带目标地址的任务后，这里按目标汇总任务与发现。</PanelEmpty>
      </Panel>,
    )
    expect(screen.getByText('下发带目标地址的任务后，这里按目标汇总任务与发现。')).toBeInTheDocument()
    expect(screen.queryByRole('link')).toBeNull()
  })
})
