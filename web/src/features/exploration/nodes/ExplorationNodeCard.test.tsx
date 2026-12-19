import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import type { NodeProps } from '@xyflow/react'
import type { ApprovalRecord } from '@/api/governance'
import type { GraphNode, LeadSpec } from '@/api/explorationgraph'
import type { ExplorationFlowNode, ExplorationNodeData } from '../layout'
import { APPROVAL_ACCENT, LEAD_ACCENT } from '../kindTheme'

// 连线端点要在 React Flow 的节点上下文里才能渲染，这里只看卡片本身
vi.mock('@xyflow/react', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@xyflow/react')>()
  return { ...actual, Handle: () => null }
})

import { ExplorationNodeCard } from './ExplorationNodeCard'

const SPEC: LeadSpec = { next: 'n', question: 'q', potential: 'p' }

const fact = (o: Partial<GraphNode> = {}): GraphNode =>
  ({
    id: 'n-1',
    task_id: 't-1',
    kind: 'observation',
    content: { statement: '后台数据库为 MariaDB 10.11.6' },
    source_type: 'executor',
    created_at: '2026-06-10T00:00:00Z',
    updated_at: '2026-06-10T00:00:00Z',
    ...o,
  }) as GraphNode

function renderCard(node: GraphNode, data: Partial<ExplorationNodeData> = {}) {
  const props = { data: { node, ...data } } as unknown as NodeProps<ExplorationFlowNode>
  const { container } = render(<ExplorationNodeCard {...props} />)
  return { card: container.querySelector('.exp-card') as HTMLElement, container }
}

describe('ExplorationNodeCard 的线索标记', () => {
  it('开着的线索：卡片四边加描边，脚印骑在卡片外面的右上角（卡片裁切溢出），头部给它让位', () => {
    const { card, container } = renderCard(fact({ lead: SPEC }))

    expect(card.classList.contains('exp-card-lead')).toBe(true)
    expect(card.style.getPropertyValue('--exp-lead').trim()).toBe(LEAD_ACCENT)
    const mark = container.querySelector('.exp-card-mark') as HTMLElement
    expect(mark).not.toBeNull()
    expect(card.contains(mark)).toBe(false)
    expect(mark.previousElementSibling).toBe(card)
    expect(mark.querySelector('.exp-card-mark, .lucide-flag')).toBeNull()
    expect(card.firstElementChild?.className).toContain('pr-9')
    expect(screen.queryByText('线索已关闭')).toBeNull()
  })

  it('线索不靠给卡片染色：底色与同类别的普通观测一模一样', () => {
    const lead = renderCard(fact({ lead: SPEC })).card
    const plain = renderCard(fact()).card
    expect(lead.style.background).toBe(plain.style.background)
    expect(lead.style.background).not.toContain(LEAD_ACCENT)
  })

  it('已关闭且被认领过的线索（图上有 pursues 边）：脚印与描边同换次级文字色——这条路走过了', () => {
    const { card, container } = renderCard(
      fact({ lead: SPEC, lead_closure: { kind: 'exhausted', reason: '之前的动作已做过' } }),
      { leadStatus: 'walked' },
    )

    expect(card.classList.contains('exp-card-lead')).toBe(false)
    expect(card.classList.contains('exp-card-lead-walked')).toBe(true)
    expect(card.style.getPropertyValue('--exp-lead').trim()).toBe('var(--text-secondary)')
    const mark = container.querySelector('.exp-card-mark') as HTMLElement
    expect(mark).not.toBeNull()
    expect(card.contains(mark)).toBe(false)
    expect(mark.classList.contains('text-text-secondary')).toBe(true)
    const icon = mark.querySelector('svg') as SVGElement
    expect(icon.style.color).toBe('')
    expect(card.firstElementChild?.className).toContain('pr-9')
    expect(screen.queryByText('线索已关闭')).toBeNull()
    expect(mark.getAttribute('title')).toContain('已走过的线索')
    expect(mark.getAttribute('title')).toContain('之前的动作已做过')
  })

  it('已关闭但没有认领边的线索：什么标记都没有——图上看不见因果的「走过」不算走过', () => {
    const { card, container } = renderCard(
      fact({ lead: SPEC, lead_closure: { kind: 'exhausted', reason: '之前的动作已做过' } }),
    )

    expect(card.classList.contains('exp-card-lead')).toBe(false)
    expect(container.querySelector('.exp-card-mark')).toBeNull()
    expect(card.firstElementChild?.className).toContain('pr-3')
    expect(screen.queryByText('线索已关闭')).toBeNull()
  })

  it('不是线索的观测：什么标记都没有', () => {
    const { card, container } = renderCard(fact())
    expect(card.classList.contains('exp-card-lead')).toBe(false)
    expect(container.querySelector('.exp-card-mark')).toBeNull()
    expect(screen.queryByText('线索已关闭')).toBeNull()
  })
})

// 加急：规划者标的动作在卡片头部标着色的「加急」（警示琥珀，不用中性白）；其余动作没有。
describe('ExplorationNodeCard 的加急标记', () => {
  const action = (over: Partial<GraphNode>): GraphNode =>
    ({ ...fact(), kind: 'action', state: 'open', source_type: 'planner', content: { instruction: '先续会话' }, ...over }) as GraphNode

  it('加急的着色：警示琥珀（text-status-warning），不用中性白', () => {
    const { card } = renderCard(action({ urgent: true }))
    const chip = within(card).getByText('加急')
    expect(chip.className).toContain('text-status-warning')
    expect(chip.className).not.toContain('text-text')
  })

  it('加急的动作标「加急」，悬停说明它为什么先派', () => {
    const { card } = renderCard(action({ urgent: true }))
    const mark = within(card).getByText('加急')
    expect(mark.getAttribute('title')).toContain('空位不够时先派')
  })

  it('没有加急的动作没有这个标记', () => {
    const { card } = renderCard(action({}))
    expect(within(card).queryByText('加急')).toBeNull()
  })
})

describe('ExplorationNodeCard 的结果类型标签', () => {
  const resultNode = (over: Partial<GraphNode> = {}): GraphNode =>
    ({
      ...fact(),
      kind: 'result',
      source_type: 'evaluator',
      priority: 'high',
      content: { statement: '通过 /download 路径穿越读取 /flag 获取 flag{demo}' },
      ...over,
    }) as GraphNode

  it('结果节点有类型展示名时在卡片底部标出', () => {
    const { card } = renderCard(resultNode({ class_name: 'Flag', metadata: { claim_class: 'flag' } }))
    expect(within(card).getByText('Flag')).toBeTruthy()
    expect(within(card).getByText('P1')).toBeTruthy()
  })

  it('没有类型的结果节点不占空徽章', () => {
    const { card } = renderCard(resultNode())
    expect(within(card).queryByText('Flag')).toBeNull()
  })
})

// 审批标记：一只手掌骑在卡片右上角，卡片四边一条与它同色的粗虚线；三态只换颜色——黄 = 等人批准，
// 绿 = 人已批准，红 = 人已驳回（APPROVAL_ACCENT）。审批已收回的不留任何标记。
describe('ExplorationNodeCard 的审批标记', () => {
  const approval = (over: Partial<ApprovalRecord>): ApprovalRecord =>
    ({
      id: 'ap-1',
      task_id: 't-1',
      node_id: 'n-1',
      requested_by: 'executor',
      rule_code: 'H1',
      rule_name: '删库删表',
      reason: '比中 H1「删库删表」：任意工具的 任意参数 匹配正则 (?i)\\bdrop\\s+table\\b',
      operations: [{ tool: 'command_run', fields: { command: 'mysql -e "DROP TABLE users"' } }],
      status: 'pending',
      note: '',
      created_at: '2026-06-10T00:00:00Z',
      ...over,
    }) as ApprovalRecord
  const action = (over: Partial<GraphNode>): GraphNode =>
    ({ ...fact(), kind: 'action', state: 'open', source_type: 'planner', content: { instruction: '改一条数据' }, ...over }) as GraphNode
  const hypothesis = (over: Partial<GraphNode>): GraphNode =>
    ({
      ...fact(),
      content: { category: 'hypothesis', statement: '改数据不需要管理员', repro: { kind: 'http' } },
      priority: 'high',
      ...over,
    }) as GraphNode
  const markOf = (container: HTMLElement) => container.querySelector('.exp-card-mark') as HTMLElement | null
  // 卡片把自己这一态的颜色写给描边（--exp-approval）；标记上的 data-approval 是它自己的状态
  const accentOf = (card: HTMLElement) => card.style.getPropertyValue('--exp-approval').trim()

  it('等人批准的动作：黄色（警示色）的粗虚线描边 + 右上角同一色的手掌标记（卡片外面），头部给它让位', () => {
    const { card, container } = renderCard(action({ state: 'awaiting_approval', approval: approval({}) }))

    expect(card.classList.contains('exp-card-approval')).toBe(true)
    expect(accentOf(card)).toBe(APPROVAL_ACCENT.pending)
    expect(APPROVAL_ACCENT.pending).toBe('var(--status-warning)')
    const mark = markOf(container)
    expect(mark).not.toBeNull()
    expect(card.contains(mark)).toBe(false)
    expect(mark!.dataset.approval).toBe('pending')
    // 圆牌；等人批准的标记在无关节点退到背景时也不退
    expect(mark!.classList.contains('rounded-full')).toBe(true)
    expect(mark!.classList.contains('exp-card-mark-awaiting')).toBe(true)
    expect(mark!.querySelector('.lucide-hand')).not.toBeNull()
    // 读屏读到「审批（等人批准）」；卡片上的状态点是「待批准」
    expect(screen.getByText('审批（等人批准）')).toBeTruthy()
    expect(within(card).getByText('待批准')).toBeTruthy()
    expect(card.firstElementChild?.className).toContain('pr-9')
    const title = mark!.getAttribute('title') ?? ''
    expect(title).toContain('执行者要做的这次调用比中规则，停下来等人决定')
    expect(title).toContain('规则：H1「删库删表」')
    expect(title).toContain('原因：比中 H1「删库删表」')
    expect(title).toContain('操作：command_run（command：mysql -e "DROP TABLE users"）')
  })

  it('等批准的假设（验证状态是待批准）同样有粗虚线与标记，悬停说明写拦下的是评估者', () => {
    const { card, container } = renderCard(
      hypothesis({ verification_status: 'awaiting_approval', approval: approval({ requested_by: 'evaluator' }) }),
    )

    expect(card.classList.contains('exp-card-approval')).toBe(true)
    expect(accentOf(card)).toBe(APPROVAL_ACCENT.pending)
    expect(markOf(container)).not.toBeNull()
    expect((markOf(container)!.getAttribute('title') ?? '')).toContain('评估者要做的这次调用比中规则')
  })

  it('人已批准：还是那只手掌与那条粗虚线，换成绿色；悬停说明写规则、谁在何时决定、批注（决定人不带 user: 前缀）', () => {
    const { card, container } = renderCard(
      action({
        state: 'running',
        approval: approval({ status: 'approved', decided_by: 'user:admin', decided_at: '2026-12-06T10:00:00Z', note: '只改这一条' }),
      }),
    )

    expect(card.classList.contains('exp-card-approval')).toBe(true)
    expect(accentOf(card)).toBe(APPROVAL_ACCENT.approved)
    expect(APPROVAL_ACCENT.approved).toBe('var(--status-success)')
    const mark = markOf(container)
    expect(mark!.dataset.approval).toBe('approved')
    expect(mark!.querySelector('.lucide-hand')).not.toBeNull()
    // 不再等人：无关节点退到背景时它跟着退
    expect(mark!.classList.contains('exp-card-mark-awaiting')).toBe(false)
    expect(screen.getByText('审批（人已批准）')).toBeTruthy()
    const title = mark!.getAttribute('title') ?? ''
    expect(title).toContain('人已批准——系统先执行这次调用')
    expect(title).toContain('admin')
    expect(title).not.toContain('user:')
    expect(title).toContain('批注：只改这一条')
  })

  it('人已驳回：换成红色；悬停说明写这一次调用不执行、动作的其余部分照做，与人的理由', () => {
    const { card, container } = renderCard(
      action({ state: 'open', approval: approval({ status: 'rejected', decided_by: 'user:admin', note: '不允许改生产数据' }) }),
    )

    expect(card.classList.contains('exp-card-approval')).toBe(true)
    expect(accentOf(card)).toBe(APPROVAL_ACCENT.rejected)
    expect(APPROVAL_ACCENT.rejected).toBe('var(--status-error)')
    const mark = markOf(container)
    expect(mark!.dataset.approval).toBe('rejected')
    expect(mark!.querySelector('.lucide-hand')).not.toBeNull()
    expect(mark!.classList.contains('exp-card-mark-awaiting')).toBe(false)
    expect(screen.getByText('审批（人已驳回）')).toBeTruthy()
    const title = mark!.getAttribute('title') ?? ''
    expect(title).toContain('人已驳回——这次调用不执行，动作的其余部分照做')
    expect(title).toContain('理由：不允许改生产数据')
  })

  it('评估者被驳回的假设：悬停说明写明这次调用不执行、这条假设记为无定论', () => {
    const { container } = renderCard(
      hypothesis({
        verification_status: 'inconclusive',
        approval: approval({ requested_by: 'evaluator', status: 'rejected', decided_by: 'user:admin', note: '不允许' }),
      }),
    )
    expect((markOf(container)!.getAttribute('title') ?? '')).toContain('人已驳回——这次调用不执行，这条假设记为无定论')
  })

  it('审批已收回（目标调整、方向关闭、任务结束）：不留任何标记，也不占角上的位置', () => {
    const { card, container } = renderCard(action({ state: 'aborted', approval: approval({ status: 'withdrawn' }) }))

    expect(card.classList.contains('exp-card-approval')).toBe(false)
    expect(accentOf(card)).toBe('')
    expect(markOf(container)).toBeNull()
    expect(card.firstElementChild?.className).toContain('pr-3')
  })

  it('没申请过审批的节点：没有标记也没有粗虚线', () => {
    const { card, container } = renderCard(action({ state: 'open' }))
    expect(card.classList.contains('exp-card-approval')).toBe(false)
    expect(accentOf(card)).toBe('')
    expect(markOf(container)).toBeNull()
  })
})

describe('ExplorationNodeCard 的已更正事实', () => {
  it('被更正的事实：主文本划掉、徽章行写「已被更正」；上面的线索随更正关闭，不留脚印', () => {
    const { card, container } = renderCard(
      fact({
        lead: SPEC,
        fact_corrected: { by_observation: 'n-fresh', reason: '账户已被禁用', at: '2026-06-11T00:00:00Z' },
        lead_closure: { kind: 'premise_refuted', reason: '依据的事实已被更正：账户已被禁用' },
      }),
    )
    expect((card.querySelector('p') as HTMLElement).className).toContain('line-through')
    expect(within(card).getByText('已被更正')).toBeTruthy()
    expect(container.querySelector('.exp-card-mark')).toBeNull()
    expect(card.classList.contains('exp-card-lead')).toBe(false)
  })

  it('仍作依据的事实：主文本不划掉，没有这个徽章', () => {
    const { card } = renderCard(fact())
    expect((card.querySelector('p') as HTMLElement).className).not.toContain('line-through')
    expect(within(card).queryByText('已被更正')).toBeNull()
  })
})
