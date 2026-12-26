import { describe, expect, it, vi, afterEach } from 'vitest'
import { getTaskGraph, getTaskSettlement, getTaskVerifications } from './explorationgraph'

const nativeFetch = globalThis.fetch
afterEach(() => {
  ;(globalThis as any).fetch = nativeFetch
  vi.clearAllMocks()
})

function mockJson(status: number, json: unknown) {
  return vi.fn().mockResolvedValue({
    ok: status >= 200 && status < 300,
    status,
    json: () => Promise.resolve(json),
  })
}

describe('探索图域 API', () => {
  it('三个端点都挂在任务之下', async () => {
    const fn = mockJson(200, {})
    ;(globalThis as any).fetch = fn

    await getTaskGraph('t1')
    await getTaskSettlement('t1')
    await getTaskVerifications('t1')
    const urls = fn.mock.calls.map((c) => c[0] as string)
    expect(urls).toContain('/api/tasks/t1/exploration/graph')
    expect(urls).toContain('/api/tasks/t1/exploration/settlement')
    expect(urls).toContain('/api/tasks/t1/exploration/verifications')
  })

  it('图与结算解出结构', async () => {
    ;(globalThis as any).fetch = mockJson(200, {
      nodes: [{ id: 'n1', kind: 'action' }],
      edges: [],
    })
    const graph = await getTaskGraph('t1')
    expect(graph.nodes).toHaveLength(1)
    expect(graph.edges).toHaveLength(0)

    ;(globalThis as any).fetch = mockJson(200, {
      results: 2,
      closed_leads: { exhausted: 1 },
      disputed: [],
      outstanding: { leads: [], directions: [], hypotheses: [], actions: [] },
    })
    const settlement = await getTaskSettlement('t1')
    expect(settlement.results).toBe(2)
    expect(settlement.closed_leads).toEqual({ exhausted: 1 })

    ;(globalThis as any).fetch = mockJson(200, { verifications: [{ id: 'v1', outcome: 'confirmed' }] })
    await expect(getTaskVerifications('t1')).resolves.toEqual({
      verifications: [{ id: 'v1', outcome: 'confirmed' }],
    })
  })
})
