import { describe, expect, it } from 'vitest'
import { approvalHint, correctionText, inconclusiveDetail, leadHasSpec, leadHint, leadMeta, nodeTitle, nodeChips, rejectionScope, resultClassLabel, stateOptions } from './kindTheme'
import type { LeadSpec, GraphNode } from '@/api/explorationgraph'
import type { ApprovalRecord } from '@/api/governance'

const SPEC: LeadSpec = { next: '用 admin 会话测其余模块', question: 'low 下是否同样可利用', potential: '每多一个模块多一条主张' }

function node(o: Partial<GraphNode> = {}): GraphNode {
  return {
    id: 'n-obj',
    task_id: 't-1',
    kind: 'objective',
    content: {},
    source_type: 'user',
    created_at: '2026-06-10T00:00:00Z',
    updated_at: '2026-06-10T00:00:00Z',
    ...o,
  }
}

describe('kindTheme（kind 视觉档案与内容提取）', () => {
  it('nodeTitle 按 kind 提取主文本', () => {
    expect(nodeTitle(node({ kind: 'objective', content: { description: '攻破 DVWA' } }))).toBe('攻破 DVWA')
    expect(nodeTitle(node({ id: 'n-act', kind: 'action', content: { instruction: '扫描登录页' } }))).toBe('扫描登录页')
    expect(nodeTitle(node({ id: 'n-obs', kind: 'observation', content: { statement: '发现弱口令' } }))).toBe('发现弱口令')
    expect(nodeTitle(node({ id: 'n-res', kind: 'result', content: { statement: 'SQLi 已坐实' } }))).toBe('SQLi 已坐实')
  })

  it('nodeTitle 主字段缺失或 content 非对象时返回空串', () => {
    expect(nodeTitle(node({ kind: 'objective', content: { title: '不是主字段' } }))).toBe('')
    expect(nodeTitle(node({ kind: 'objective', content: null }))).toBe('')
    expect(nodeTitle(node({ kind: 'action', content: '纯字符串载荷' }))).toBe('')
  })

  it('nodeChips：action 状态与加急上卡，无分类徽章、没有优先级', () => {
    const chips = nodeChips(
      node({ id: 'n-act', kind: 'action', state: 'running', urgent: true, content: { instruction: '列出入口' } }),
    )
    expect(chips.state?.label).toBe('执行中')
    expect(chips.category).toBeUndefined()
    expect(chips.urgent).toBe(true)
    expect(chips.priority).toBeUndefined()
    expect(chips.verification).toBeUndefined()
    expect(nodeChips(node({ id: 'n-act', kind: 'action', state: 'open', content: { instruction: '列出入口' } })).urgent).toBeUndefined()
  })

  it('nodeChips：假设观察带分类/验证状态，优先级取节点层（P2 不上卡）', () => {
    const chips = nodeChips(
      node({
        id: 'n-obs',
        kind: 'observation',
        verification_status: 'refuted',
        priority: 'medium',
        content: { category: 'hypothesis' },
      }),
    )
    expect(chips.category).toBe('假设')
    expect(chips.verification).toBe('已证伪')
    expect(chips.priority).toBeUndefined()

    const high = nodeChips(node({ id: 'n-obs2', kind: 'observation', priority: 'high', content: { category: 'hypothesis' } }))
    expect(high.priority?.code).toBe('P1')
  })

  it('无定论的假设在卡片上写原因：人驳回 / 评估没跑通；没记原因的仍写无定论', () => {
    const inconclusive = (metadata?: unknown) =>
      node({
        id: 'n-obs',
        kind: 'observation',
        verification_status: 'inconclusive',
        metadata,
        content: { category: 'hypothesis' },
      })
    expect(nodeChips(inconclusive({ inconclusive_reason: 'not_approved' })).verification).toBe('人驳回')
    expect(nodeChips(inconclusive({ inconclusive_reason: 'judge_unavailable' })).verification).toBe('评估没跑通')
    // 词表之外的原因仍写状态
    expect(nodeChips(inconclusive({ inconclusive_reason: '别的原因' })).verification).toBe('无定论')
    expect(nodeChips(inconclusive()).verification).toBe('无定论')

    const detail = '验证要做的一步人驳回过：不允许删表'
    expect(inconclusiveDetail(inconclusive({ inconclusive_reason: 'not_approved', inconclusive_detail: ` ${detail} ` }))).toBe(detail)
    expect(inconclusiveDetail(inconclusive())).toBe('')
  })

  it('nodeChips：事实观察只有分类，没有验证状态', () => {
    const chips = nodeChips(node({ id: 'n-fact', kind: 'observation', content: { category: 'behavior' } }))
    expect(chips.category).toBe('行为')
    expect(chips.verification).toBeUndefined()
  })

  it('nodeChips 与 resultClassLabel：结果节点带类型标签（优先 class_name，兜底 metadata.claim_class）', () => {
    const flagRes = node({
      id: 'n-res-1',
      kind: 'result',
      priority: 'high',
      class_name: 'Flag',
      metadata: { claim_class: 'flag' },
      content: { statement: '通过路径穿越读出 flag{demo}' },
    })
    expect(resultClassLabel(flagRes)).toBe('Flag')
    expect(nodeChips(flagRes).claimClass).toBe('Flag')
    expect(nodeChips(flagRes).verification).toBeUndefined()

    const fallbackRes = node({
      id: 'n-res-2',
      kind: 'result',
      metadata: { claim_class: 'custom_bug' },
    })
    expect(resultClassLabel(fallbackRes)).toBe('custom_bug')
    expect(resultClassLabel(node({ id: 'n-obs-3', kind: 'observation', class_name: 'Flag' }))).toBeUndefined()
  })
})

describe('kindTheme（线索与否决范围）', () => {
  const fact = (o: Partial<GraphNode> = {}) =>
    node({ kind: 'observation', content: { statement: '上传目录可写' }, ...o })

  it('线索是事实观察的顶层字段 lead：带它的事实是线索；假设观察即使带了也不是', () => {
    expect(leadMeta(fact())).toBeNull()
    expect(leadMeta(fact({ lead: SPEC, verification_status: 'pending' }))).toBeNull()
    expect(leadMeta(fact({ lead: SPEC }))).toEqual({ closed: false, detail: '', spec: SPEC })
    // 线索成为结构化字段之前落图的没有三样
    expect(leadMeta(fact({ lead: { next: '', question: '', potential: '' } }))).toEqual({
      closed: false,
      detail: '',
      spec: { next: '', question: '', potential: '' },
    })
  })

  it('关闭原因由类别与理由拼成；类别不在词表里按原值，缺理由只剩类别', () => {
    expect(leadMeta(fact({ lead: SPEC, lead_closure: { kind: 'dry', reason: '' } }))).toEqual({
      closed: true,
      detail: '干涸',
      spec: SPEC,
    })
    expect(leadMeta(fact({ lead: SPEC, lead_closure: { kind: 'out_of_scope', reason: ' 不在本期范围 ' } }))).toEqual({
      closed: true,
      detail: '超出任务目标：不在本期范围',
      spec: SPEC,
    })
    expect(leadMeta(fact({ lead: SPEC, lead_closure: { kind: 'odd', reason: '' } }))).toEqual({
      closed: true,
      detail: 'odd',
      spec: SPEC,
    })
  })

  it('悬停说明：有三样的逐行写，旧线索只有一句通用的说明', () => {
    expect(leadHint({ closed: false, detail: '', spec: SPEC })).toBe(
      [
        '线索：执行者已踩通、尚未推进到结论的路径',
        '下一步：用 admin 会话测其余模块',
        '要弄清：low 下是否同样可利用',
        '能换来：每多一个模块多一条主张',
      ].join('\n'),
    )
    const legacy = { next: '', question: '', potential: '' }
    expect(leadHint({ closed: false, detail: '', spec: legacy })).toBe('线索：执行者已踩通、尚未推进到结论的路径')
    expect(leadHasSpec({ ...legacy, question: 'q' })).toBe(true)
  })

  it('卡片的线索标记：开着与关闭的都带三样，关闭的带上关闭类别与理由', () => {
    expect(nodeChips(fact({ lead: SPEC })).lead).toEqual({ closed: false, detail: '', spec: SPEC })
    expect(nodeChips(fact({ lead: SPEC, lead_closure: { kind: 'dry', reason: '' } })).lead).toEqual({
      closed: true,
      spec: SPEC,
      detail: '干涸',
    })
    expect(nodeChips(fact()).lead).toBeUndefined()
  })

  it('否决范围只在已否决的动作上有：没记范围按只否决这一步', () => {
    const action = (o: Partial<GraphNode> = {}) => node({ kind: 'action', state: 'rejected', ...o })
    expect(rejectionScope(action())).toBe('step')
    expect(rejectionScope(action({ metadata: { rejected_scope: 'lead' } }))).toBe('lead')
    expect(rejectionScope(action({ state: 'running' }))).toBeNull()
  })
})

// 审批标记的悬停说明：人驳回之后这次调用的去向，执行者与评估者不同；连动作一起否决的写明动作被否决。
describe('approvalHint', () => {
  const decided: ApprovalRecord = {
    id: 'ap-1',
    task_id: 't-1',
    node_id: 'n-act',
    requested_by: 'executor',
    rule_code: 'H1',
    rule_name: '删文件',
    reason: '比中 H1「删文件」',
    status: 'rejected',
    note: '别删',
    decided_by: 'user:admin',
    decided_at: '2026-06-10T00:00:00Z',
    created_at: '2026-06-10T00:00:00Z',
  }
  const rejected = (over: Partial<ApprovalRecord>) => node({ id: 'n-act', kind: 'action', state: 'rejected', approval: { ...decided, ...over } })

  it('执行者被驳回：这次调用不执行，动作的其余部分照做；带着规则、决定人与理由', () => {
    const hint = approvalHint(rejected({}))
    expect(hint).toContain('审批：人已驳回——这次调用不执行，动作的其余部分照做（admin，')
    expect(hint).toContain('规则：H1「删文件」')
    expect(hint).toContain('理由：别删')
  })

  it('连动作一起否决：写明动作被否决，智能体只交回已经查明的事实', () => {
    expect(approvalHint(rejected({ veto_action: true }))).toContain('审批：人已驳回——动作被否决，其余步骤不做，智能体只交回已经查明的事实')
  })

  it('评估者被驳回：这条假设记为无定论', () => {
    expect(approvalHint(rejected({ requested_by: 'evaluator' }))).toContain('审批：人已驳回——这次调用不执行，这条假设记为无定论')
  })
})

// 状态筛选的选项只列图里实际有的状态。
describe('stateOptions', () => {
  it('只列有节点的状态，按生命周期的先后，带节点数', () => {
    expect(stateOptions({ completed: 10, running: 1, open: 1 }, 'all')).toEqual([
      { value: 'open', label: '待处理', count: 1 },
      { value: 'running', label: '执行中', count: 1 },
      { value: 'completed', label: '已完成', count: 10 },
    ])
    expect(stateOptions({}, 'all')).toEqual([])
  })

  it('当前选中的状态即使图上已经没有也留着，计数为 0', () => {
    expect(stateOptions({ completed: 3 }, 'failed')).toEqual([
      { value: 'completed', label: '已完成', count: 3 },
      { value: 'failed', label: '失败', count: 0 },
    ])
  })

  it('被规划层更正的事实：上面的线索随之关闭（说法同「前提已证伪」），卡片徽章带「已被更正」；仍作依据的都不带', () => {
    const stale = node({
      id: 'n-stale',
      kind: 'observation',
      lead: SPEC,
      content: { statement: 'admin 可以登录' },
      fact_corrected: { by_observation: 'n-fresh', reason: ' 账户已被禁用 ', at: '2026-06-11T00:00:00Z' },
      // 线索随更正关闭是后端推导的（与规划者看到的同一份），页面照它显示
      lead_closure: { kind: 'premise_refuted', reason: '依据的事实已被更正：账户已被禁用' },
    })
    expect(correctionText(stale)).toBe('账户已被禁用')
    expect(leadMeta(stale)).toEqual({
      closed: true,
      detail: '前提已证伪：依据的事实已被更正：账户已被禁用',
      spec: SPEC,
    })
    expect(nodeChips(stale).corrected).toBe(true)
    expect(nodeChips(stale).lead?.closed).toBe(true)

    const live = node({ id: 'n-live', kind: 'observation', lead: SPEC, content: {} })
    expect(correctionText(live)).toBe('')
    expect(nodeChips(live).corrected).toBeUndefined()
    expect(leadMeta(live)?.closed).toBe(false)
  })
})
