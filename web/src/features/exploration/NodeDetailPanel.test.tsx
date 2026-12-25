import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { rejectTaskAction } from '@/api/tasks'
import { fullTime } from '@/lib/format'
import { NodeDetailPanel } from './NodeDetailPanel'
import type { GraphNode, LeadSpec } from '@/api/explorationgraph'

vi.mock('@/api/tasks', () => ({ rejectTaskAction: vi.fn(async () => undefined) }))

const node: GraphNode = {
  id: 'n1',
  task_id: 't1',
  kind: 'action',
  content: { instruction: '很长的动作指令'.repeat(50), reasoning: '规划理由' },
  state: 'running',
  source_type: 'planner',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
}

describe('NodeDetailPanel', () => {
  // 详情正文超长时在浮层内滚动：滚动区要能键盘聚焦，否则键盘用户读不到被裁掉的部分。
  it('正文滚动区可键盘聚焦并有可访问名称', () => {
    render(<NodeDetailPanel node={node} onClose={vi.fn()} />)
    const body = screen.getByRole('region', { name: '节点详情' })
    expect(body.getAttribute('tabindex')).toBe('0')
  })

  // 挂在派生目标下的动作：详情里写明它所属的方向；直接挂在根目标下的动作不写这一行。
  it('动作有所属方向时写明，没有时不写', () => {
    const direction: GraphNode = {
      ...node,
      id: 'd1',
      kind: 'objective',
      state: undefined,
      content: { description: '换一个登录入口' },
    }
    const { rerender } = render(<NodeDetailPanel node={node} direction={direction} onClose={vi.fn()} />)
    expect(screen.getByText('所属方向：换一个登录入口')).toBeTruthy()

    rerender(<NodeDetailPanel node={node} onClose={vi.fn()} />)
    expect(screen.queryByText(/所属方向/)).toBeNull()
  })

  // 方向关闭时带着类别与理由：详情里写出来，复核时监察者有过异议的另起一行写出；进行中的方向
  // 没有关闭批注，不写这一行。
  it('已关闭的方向写明关闭的类别、理由与异议', () => {
    const closed: GraphNode = {
      ...node,
      id: 'd1',
      kind: 'objective',
      state: 'aborted',
      direction_closed: { kind: 'moot', reason: '目标已有答案', objection: '目标要查全，这个方向还没做过' },
      content: { description: '打文件包含' },
    }
    const { unmount } = render(<NodeDetailPanel node={closed} onClose={vi.fn()} />)
    expect(screen.getByText(/关闭：已无必要：目标已有答案/)).toBeTruthy()
    expect(screen.getByText(/监察者的异议：目标要查全，这个方向还没做过/)).toBeTruthy()
    unmount()
    render(<NodeDetailPanel node={{ ...closed, state: 'open', direction_closed: undefined }} onClose={vi.fn()} />)
    expect(screen.queryByText(/关闭：/)).toBeNull()
  })

  it('关闭按钮有可访问名称', () => {
    const onClose = vi.fn()
    render(<NodeDetailPanel node={node} onClose={onClose} />)
    screen.getByRole('button', { name: '关闭详情' }).click()
    expect(onClose).toHaveBeenCalledOnce()
  })

  it('内容字段标题用中文展示名，分类值经词表翻译', () => {
    const obs: GraphNode = {
      ...node,
      kind: 'observation',
      state: undefined,
      content: {
        statement: '捕获 flag{demo}',
        category: 'hypothesis',
        reasoning: '出自 /download 响应',
        repro: { kind: 'steps' },
      },
    }
    render(<NodeDetailPanel node={obs} onClose={vi.fn()} />)
    // 契约固定字段给中文名
    expect(screen.getByText('推理依据')).toBeTruthy()
    expect(screen.getByText('复现配方')).toBeTruthy()
    expect(screen.getByText('分类')).toBeTruthy()
    // 枚举值经词表翻译，不再裸露英文
    expect(screen.getByText('假设')).toBeTruthy()
    expect(screen.queryByText('hypothesis')).toBeNull()
    expect(screen.queryByText('reasoning')).toBeNull()
  })
})

describe('NodeDetailPanel 已否决动作', () => {
  it('显示已否决状态、否决方与理由', () => {
    render(
      <NodeDetailPanel
        node={{
          ...node,
          state: 'rejected',
          state_reason: '超出授权范围',
          metadata: { rejected_by: 'user' },
        }}
        onClose={vi.fn()}
      />,
    )
    expect(screen.getByText('已否决')).toBeTruthy()
    // 用户的否决一律只否决这一步
    expect(screen.getByText('否决（用户，只否决这一步）：超出授权范围')).toBeTruthy()
  })

  it('监察者的否决写明范围：只否决这一步，还是连它跟进的线索一起', () => {
    const rejected = (scope: string): GraphNode => ({
      ...node,
      state: 'rejected',
      state_reason: '对象不在目标范围内',
      metadata: { rejected_by: 'monitor', rejected_scope: scope },
    })
    const { unmount } = render(<NodeDetailPanel node={rejected('lead')} onClose={vi.fn()} />)
    expect(screen.getByText('否决（监察者，连它跟进的线索一起）：对象不在目标范围内')).toBeTruthy()
    unmount()
    render(<NodeDetailPanel node={rejected('step')} onClose={vi.fn()} />)
    expect(screen.getByText('否决（监察者，只否决这一步）：对象不在目标范围内')).toBeTruthy()
  })
})

describe('NodeDetailPanel 线索', () => {
  const SPEC: LeadSpec = { next: '用 admin 会话测其余模块', question: 'low 下是否同样可利用', potential: '每多一个模块多一条主张' }
  const lead = (over: Partial<GraphNode> = {}, spec: LeadSpec = SPEC): GraphNode => ({
    ...node,
    kind: 'observation',
    state: undefined,
    content: { statement: '上传目录可写且可执行', category: 'access' },
    lead: spec,
    ...over,
  })

  it('开着的线索：详情标出「线索：待深挖」，并列出三样', () => {
    render(<NodeDetailPanel node={lead()} onClose={vi.fn()} />)
    expect(screen.getByText('线索')).toBeTruthy()
    expect(screen.getByText('待深挖')).toBeTruthy()
    expect(screen.queryByText(/线索已关闭/)).toBeNull()
    const spec = screen.getByRole('region', { name: '线索' })
    expect(within(spec).getByText('下一步').nextElementSibling?.textContent).toBe(SPEC.next)
    expect(within(spec).getByText('要弄清').nextElementSibling?.textContent).toBe(SPEC.question)
    expect(within(spec).getByText('能换来').nextElementSibling?.textContent).toBe(SPEC.potential)
  })

  it('线索成为结构化字段之前落图的没有三样：详情里不列空的三样', () => {
    render(<NodeDetailPanel node={lead({}, { next: '', question: '', potential: '' })} onClose={vi.fn()} />)
    expect(screen.getByText('待深挖')).toBeTruthy()
    expect(screen.queryByRole('region', { name: '线索' })).toBeNull()
  })

  it('已关闭的线索带关闭原因（类别与理由）', () => {
    render(
      <NodeDetailPanel
        node={lead({ lead_closure: { kind: 'blocked', reason: '需要管理员凭据' } })}
        onClose={vi.fn()}
      />,
    )
    expect(screen.getByText('已关闭')).toBeTruthy()
    expect(screen.getByText('线索已关闭（受阻：需要管理员凭据）')).toBeTruthy()
  })
})

describe('NodeDetailPanel 否决动作', () => {
  const renderWithQuery = (n: GraphNode) =>
    render(
      <QueryClientProvider client={new QueryClient()}>
        <NodeDetailPanel node={n} onClose={vi.fn()} />
      </QueryClientProvider>,
    )

  it('待执行或执行中的动作可否决，原因必填', async () => {
    renderWithQuery(node)
    fireEvent.click(screen.getByRole('button', { name: '否决动作' }))
    const confirm = screen.getByRole('button', { name: '确认否决' }) as HTMLButtonElement
    expect(confirm.disabled).toBe(true)
    fireEvent.change(screen.getByLabelText('否决原因'), { target: { value: ' 超出授权范围 ' } })
    fireEvent.click(confirm)
    await waitFor(() => expect(rejectTaskAction).toHaveBeenCalledWith('t1', 'n1', '超出授权范围'))
  })

  it('已结束的动作与非动作节点没有否决入口', () => {
    renderWithQuery({ ...node, state: 'completed' })
    expect(screen.queryByRole('button', { name: '否决动作' })).toBeNull()
  })
})

describe('NodeDetailPanel 结果节点的复现与验证视图', () => {
  const ctfResult: GraphNode = {
    id: 'r-flag',
    task_id: 't1',
    kind: 'result',
    priority: 'high',
    class_name: 'Flag',
    source_type: 'evaluator',
    content: { statement: '通过 /download 路径穿越拿到口令，登录后台在 /admin/flag 获取 flag{demo}' },
    metadata: { claim_class: 'flag' },
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-01T00:00:00Z',
  }
  const sourceHyp: GraphNode = {
    ...ctfResult,
    id: 'h-flag',
    kind: 'observation',
    class_name: undefined,
    source_type: 'executor',
    verification_status: 'confirmed',
  }

  it('steps 配方结果展示类型、档位、复现步骤、坐实判据、评估理由与来源假设跳转，且省略多余的空内容占位', () => {
    const onSelectNode = vi.fn()
    render(
      <NodeDetailPanel
        node={ctfResult}
        sourceHypothesis={sourceHyp}
        corroborationCount={2}
        onSelectNode={onSelectNode}
        verification={{
          id: 'v-1',
          task_id: 't1',
          node_id: 'h-flag',
          repro: {
            kind: 'steps',
            recipe: { steps: '1. 访问 /download?file=../../app/config.py 拿到口令\n2. 登录 /admin 访问 /admin/flag' },
            assert: { description: '流量 GET /admin/flag 中出现 flag{demo} 且非诱饵' },
          },
          outcome: 'confirmed',
          evidence: {
            verification_tier: 'judge_only',
            reasoning: '核对流量 GET /admin/flag 响应确含 flag{demo}，非诱饵',
          },
          duration_ms: 950,
          created_at: '2026-12-01T00:00:05Z',
        }}
        onClose={vi.fn()}
      />,
    )

    expect(screen.getByText('Flag')).toBeTruthy()
    expect(screen.getByText('仅终判')).toBeTruthy()
    expect(screen.getByText('另有 2 次确认')).toBeTruthy()
    expect(screen.getByText('复现步骤')).toBeTruthy()
    expect(screen.queryByText('复现命令')).toBeNull()
    expect(screen.getByText(/\/download\?file=\.\.\/\.\.\/app\/config\.py/)).toBeTruthy()
    expect(screen.getByText(/坐实判据：流量 GET \/admin\/flag/)).toBeTruthy()
    expect(screen.getByText('核对流量 GET /admin/flag 响应确含 flag{demo}，非诱饵')).toBeTruthy()
    expect(screen.getByText('原始验证记录')).toBeTruthy()
    // 没有 impact / suggestion 等其他内容字段时，不渲染空的「（无其他字段）」占位
    expect(screen.queryByText('（无其他字段）')).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: /来源假设/ }))
    expect(onSelectNode).toHaveBeenCalledWith('h-flag')
  })

  it('http 配方结果展示可复制复现命令与机器证据', () => {
    render(
      <NodeDetailPanel
        node={{ ...ctfResult, class_name: 'SQL 注入' }}
        verification={{
          id: 'v-2',
          task_id: 't1',
          node_id: 'h-sqli',
          repro: {
            kind: 'http',
            recipe: {
              request: { method: 'GET', url: 'http://t/search?id=1', headers: {}, body: '' },
              baseline: { method: 'GET', url: 'http://t/search?id=0', headers: {}, body: '' },
            },
          },
          outcome: 'confirmed',
          evidence: {
            verification_tier: 'full_gate',
            reasoning: '响应返回全量用户记录，基线无此特征',
            url: 'http://t/search?id=1',
            method: 'GET',
            status_code: 200,
            baseline_status_code: 200,
            assert_reasons: ['body 含 "admin" ✓'],
          },
          duration_ms: 42,
          created_at: '2026-12-01T00:00:05Z',
        }}
        onClose={vi.fn()}
      />,
    )

    expect(screen.getByText('SQL 注入')).toBeTruthy()
    expect(screen.getByText('机器复放 + 终判')).toBeTruthy()
    expect(screen.getByText('复现命令')).toBeTruthy()
    expect(screen.getByLabelText('复现命令').textContent).toContain("curl -X GET 'http://t/search?id=1'")
    expect(screen.getByText('机器证据')).toBeTruthy()
    expect(screen.getByText(/body 含 "admin"/)).toBeTruthy()
  })
})

describe('NodeDetailPanel 无定论的假设', () => {
  const hypothesis = (metadata?: unknown): GraphNode => ({
    id: 'h-inconclusive',
    task_id: 't1',
    kind: 'observation',
    source_type: 'executor',
    content: { category: 'hypothesis', statement: '改名接口可以改别人的数据' },
    verification_status: 'inconclusive',
    metadata,
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-01T00:00:00Z',
  })
  // 人驳回过验证要做的一步：机器预跑之前就落定的那条审计记录（phase = prerun，带着无定论的原因），
  // 一个请求都没有发出
  const verification = {
    id: 'v-inconclusive',
    task_id: 't1',
    node_id: 'h-inconclusive',
    repro: { kind: 'http', recipe: { request: { method: 'GET', url: 'http://t/delete.php?id=1' } } },
    outcome: 'inconclusive' as const,
    evidence: { inconclusive_reason: 'not_approved', phase: 'prerun' },
    duration_ms: 0,
    created_at: '2026-12-01T00:00:05Z',
  }

  // 没有结论的验证写明为什么：人驳回的，看图的人一眼知道是自己（或同事）挡下的、理由是什么
  it('人驳回了验证要做的一步：验证写「人驳回」，复现与验证里写明人的理由', () => {
    const detail = '验证要做的一步人驳回过：不允许删数据'
    render(
      <NodeDetailPanel
        node={hypothesis({ inconclusive_reason: 'not_approved', inconclusive_detail: detail })}
        verification={verification}
        onClose={vi.fn()}
      />,
    )
    expect(screen.getByText('无定论')).toBeTruthy()
    expect(screen.getAllByText('人驳回')).toHaveLength(1)
    expect(screen.getByText(detail)).toBeTruthy()
  })

  // 没有复现就没有机器证据：配方里的请求没有发出，不列成「机器证据」，也没有验证时刻
  it('人驳回了验证要做的一步：不把没有发出的请求列成机器证据', () => {
    render(
      <NodeDetailPanel
        node={hypothesis({ inconclusive_reason: 'not_approved', inconclusive_detail: '没有复现' })}
        verification={verification}
        onClose={vi.fn()}
      />,
    )
    expect(screen.getByText('复现命令')).toBeTruthy()
    expect(screen.queryByText('机器证据')).toBeNull()
    expect(screen.queryByText('http://t/delete.php?id=1')).toBeNull()
    expect(screen.queryByText('评估理由')).toBeNull()
    expect(screen.queryByText(/^验证时刻/)).toBeNull()
  })

  it('评估环节没跑通的：写原因，没有说明时不留空的说明块', () => {
    render(
      <NodeDetailPanel
        node={hypothesis({ inconclusive_reason: 'judge_unavailable' })}
        verification={{
          ...verification,
          evidence: {
            inconclusive_reason: 'judge_unavailable',
            verification_tier: 'full_gate',
            reasoning: '评估环节没跑通',
            url: 'http://t/login.php',
            method: 'GET',
            status_code: 200,
          },
        }}
        onClose={vi.fn()}
      />,
    )
    expect(screen.getAllByText('评估没跑通')).toHaveLength(1)
    expect(screen.queryByText('人驳回')).toBeNull()
    // 机器复放跑过了才没有结论：复放的证据与评估理由照常列出
    expect(screen.getByText('机器证据')).toBeTruthy()
    expect(screen.getByText('评估理由')).toBeTruthy()
    expect(screen.getByText(/^验证时刻/)).toBeTruthy()
  })

  // 被规划层更正的事实：详情写明理由，并可跳到更正它的那条；执行者报告的前提按中文名列在内容里。
  it('被更正的事实写明理由并能跳到更正依据；执行者报告的前提有中文名', () => {
    const corrector: GraphNode = {
      ...node,
      id: 'n-fresh',
      kind: 'observation',
      state: undefined,
      content: { statement: 'admin 已被禁用' },
    }
    const stale: GraphNode = {
      ...node,
      id: 'n-stale',
      kind: 'observation',
      state: undefined,
      content: { statement: 'admin 可以登录', premise_overturned: '管理员会话可以一直用' },
      fact_corrected: { by_observation: 'n-fresh', reason: '账户已被禁用', at: '2026-06-11T00:00:00Z' },
    }
    const onSelectNode = vi.fn()
    render(<NodeDetailPanel node={stale} corrector={corrector} onSelectNode={onSelectNode} onClose={vi.fn()} />)
    const record = screen.getByRole('region', { name: '更正' })
    expect(record).toHaveTextContent(`更正记录时间：${fullTime('2026-06-11T00:00:00Z')}`)
    expect(record).toHaveTextContent('已被更正：账户已被禁用')
    expect(screen.getByRole('region', { name: '节点详情' })).toHaveTextContent('原文：admin 可以登录')
    fireEvent.click(screen.getByRole('button', { name: /更正依据：admin 已被禁用/ }))
    expect(onSelectNode).toHaveBeenCalledWith('n-fresh')
    expect(screen.getByText('与前提不符')).toBeTruthy()
    expect(screen.getByText('管理员会话可以一直用')).toBeTruthy()
  })

  it('更正依据不在图上时显示编号和当前不可用，不猜更正人', () => {
    const stale: GraphNode = {
      ...node,
      kind: 'observation',
      state: undefined,
      content: { statement: '旧事实' },
      fact_corrected: { by_observation: 'n-missing', reason: '新证据推翻旧值', at: '2026-06-11T00:00:00Z' },
    }
    render(<NodeDetailPanel node={stale} onClose={vi.fn()} onSelectNode={vi.fn()} />)
    const record = screen.getByRole('region', { name: '更正' })
    expect(record).toHaveTextContent('更正依据：n-missing（当前不可用）')
    expect(within(record).queryByRole('button')).toBeNull()
    expect(record).not.toHaveTextContent(/规划者|执行者|评估者|监察者/)
  })

  it('没有更正批注的事实不出现「更正」一节', () => {
    render(
      <NodeDetailPanel
        node={{ ...node, kind: 'observation', state: undefined, content: { statement: '一条事实' } }}
        onClose={vi.fn()}
      />,
    )
    expect(screen.queryByRole('region', { name: '更正' })).toBeNull()
  })
})
