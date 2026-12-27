import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { Settlement, SettlementItem } from '@/api/explorationgraph'
import { SettlementDetails } from './SettlementDetails'

const item = (id: string, statement?: string): SettlementItem => ({ id, statement }) as SettlementItem
const outstanding = (over: Partial<Settlement['outstanding']> = {}): Settlement['outstanding'] =>
  ({ leads: [], directions: [], hypotheses: [], actions: [], ...over }) as Settlement['outstanding']

describe('SettlementDetails 关闭异议', () => {
  it('没记录过显示未记录；记录了但为空只在历史段说「无」', () => {
    const none = render(<SettlementDetails disputed={null} outstanding={null} />)
    expect(none.container.textContent).toContain('关闭异议未记录')
    none.unmount()

    // 结算没落定（live 里还看不到）：空异议什么都不说，不冒充「无异议」
    const emptyLive = render(<SettlementDetails disputed={[]} outstanding={null} />)
    expect(emptyLive.container.textContent).not.toContain('无关闭异议')
    emptyLive.unmount()

    const emptyHistorical = render(<SettlementDetails disputed={[]} outstanding={null} historical />)
    expect(emptyHistorical.container.textContent).toContain('无关闭异议')
  })

  it('有异议的关闭逐条列出：规划者的依据与监察者的异议都在', () => {
    const disputed: SettlementItem[] = [
      { id: 'l1', statement: '后台地址线索', kind: 'not_worth', reason: '不再追', objection: '其实没试过弱口令' } as SettlementItem,
    ]
    render(<SettlementDetails disputed={disputed} outstanding={null} />)
    expect(screen.getByText('监察者有异议的关闭（1）')).toBeInTheDocument()
    expect(screen.getByText('后台地址线索')).toBeInTheDocument()
    expect(screen.getByText(/规划者（价值够不上一个动作）：不再追/)).toBeInTheDocument()
    expect(screen.getByText('监察者：其实没试过弱口令')).toBeInTheDocument()
  })
})

describe('SettlementDetails 未结事项', () => {
  it('没记录过显示未记录；全落定显示无未结事项', () => {
    const none = render(<SettlementDetails disputed={null} outstanding={null} />)
    expect(none.container.textContent).toContain('未结事项未记录')
    none.unmount()

    const settled = render(<SettlementDetails disputed={null} outstanding={outstanding()} />)
    expect(settled.getByText('无未结事项')).toBeInTheDocument()
  })

  it('按组列出遗留：statement 优先于编号，空组不占标题', () => {
    render(
      <SettlementDetails
        disputed={[]}
        outstanding={outstanding({ leads: [item('n1', '后台地址没试过')], hypotheses: [item('h9')] })}
      />,
    )
    expect(screen.getByText('遗留的线索（1）')).toBeInTheDocument()
    expect(screen.getByText('后台地址没试过')).toBeInTheDocument()
    expect(screen.getByText('h9')).toBeInTheDocument() // 没有主文本的落编号
    expect(screen.queryByText(/方向/)).not.toBeInTheDocument()
    expect(screen.queryByText(/没做完的动作/)).not.toBeInTheDocument()
  })

  it('进行中（live）的措辞是「还开着的」，历史是「遗留的」', () => {
    const live = render(
      <SettlementDetails disputed={[]} outstanding={outstanding({ actions: [item('a1', '还差一步')] })} live />,
    )
    expect(live.getByText('还开着的没做完的动作（1）')).toBeInTheDocument()
  })
})
