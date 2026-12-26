import { describe, expect, it, vi, afterEach } from 'vitest'
import {
  actorLabel,
  batchApprovalRules,
  countPendingApprovals,
  createApprovalRule,
  createConstraint,
  decideApproval,
  deleteApprovalRule,
  deleteConstraint,
  getApproval,
  getApprovalCatalog,
  listApprovals,
  listConstraints,
  restoreApprovalRule,
  updateApprovalRule,
  updateConstraint,
  updateBatchConstraints,
} from './governance'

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

describe('治理域 API', () => {
  it('actorLabel 去掉 user: 前缀，其余原样', () => {
    expect(actorLabel('user:admin')).toBe('admin')
    expect(actorLabel('system')).toBe('system')
    expect(actorLabel(undefined)).toBe('')
  })

  it('通用约束的增改删', async () => {
    const fn = mockJson(200, { constraint: {} })
    ;(globalThis as any).fetch = fn

    await createConstraint('不做破坏性操作', true)
    expect(fn).toHaveBeenCalledWith('/api/constraints', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ body: '不做破坏性操作', enabled: true }),
    })

    await updateConstraint('C1', '新边界', false)
    expect(fn).toHaveBeenCalledWith('/api/constraints/C1', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ body: '新边界', enabled: false }),
    })

    await deleteConstraint('C1')
    expect(fn).toHaveBeenCalledWith('/api/constraints/C1', { method: 'DELETE' })
  })

  it('listConstraints GET', async () => {
    const fn = mockJson(200, { items: [] })
    ;(globalThis as any).fetch = fn

    await listConstraints()
    expect(fn).toHaveBeenCalledWith('/api/constraints')
  })

  it('审批规则：新建、修改、删除、恢复、批量', async () => {
    const fn = mockJson(200, {})
    ;(globalThis as any).fetch = fn
    const draft = { name: '规则', triggers: [] } as never

    await createApprovalRule(draft)
    expect(fn).toHaveBeenCalledWith('/api/approval-rules', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(draft),
    })

    await updateApprovalRule('H1', draft)
    expect(fn).toHaveBeenCalledWith('/api/approval-rules/H1', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(draft),
    })

    await deleteApprovalRule('H1')
    expect(fn).toHaveBeenCalledWith('/api/approval-rules/H1', { method: 'DELETE' })

    await restoreApprovalRule('H1')
    expect(fn).toHaveBeenCalledWith('/api/approval-rules/H1/restore', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    })

    const batch = mockJson(200, { affected: 0 })
    ;(globalThis as any).fetch = batch
    await expect(batchApprovalRules(['H1', 'H2'], 'disable')).resolves.toBe(0)
    expect(batch).toHaveBeenCalledWith('/api/approval-rules/batch', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ ids: ['H1', 'H2'], action: 'disable' }),
    })
  })

  it('规则目录解出 tools', async () => {
    ;(globalThis as any).fetch = mockJson(200, { tools: [{ tool: 'command_run' }] })
    await expect(getApprovalCatalog()).resolves.toEqual([{ tool: 'command_run' }])
  })

  it('审批收件箱：筛选进查询串、角标读 pending 字段、详情与决定', async () => {
    const list = mockJson(200, { approvals: [], total: 0 })
    ;(globalThis as any).fetch = list

    await listApprovals({ status: 'pending', limit: 20 })
    const url = (list.mock.calls[0] as unknown as string[])[0] as string
    expect(url).toContain('/api/approvals?')
    expect(url).toContain('status=pending')
    expect(url).toContain('limit=20')

    const count = mockJson(200, { pending: 3 })
    ;(globalThis as any).fetch = count
    await expect(countPendingApprovals()).resolves.toBe(3)
    expect(count).toHaveBeenCalledWith('/api/approvals/count')

    const detail = mockJson(200, { approval: { id: 'ap1' } })
    ;(globalThis as any).fetch = detail
    await expect(getApproval('ap1')).resolves.toEqual({ id: 'ap1' })

    const decide = mockJson(200, {})
    ;(globalThis as any).fetch = decide
    await decideApproval('ap1', 'approve', '可以', true)
    expect(decide).toHaveBeenCalledWith('/api/approvals/ap1/decision', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ decision: 'approve', note: '可以', veto_action: true }),
    })
  })

  it('批次约束 PUT 到 assignment 子资源', async () => {
    const fn = mockJson(200, {})
    ;(globalThis as any).fetch = fn

    await updateBatchConstraints('asg1', '只测内网')
    expect(fn).toHaveBeenCalledWith('/api/assignments/asg1/constraints', {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ constraints: '只测内网' }),
    })
  })
})
