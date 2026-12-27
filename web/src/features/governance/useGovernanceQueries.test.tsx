import { describe, expect, it, vi, beforeEach } from 'vitest'
import { renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import type { ApprovalItem, StandingConstraint } from '@/api/governance'
import {
  batchApprovalRules,
  countPendingApprovals,
  createConstraint,
  decideApproval,
  getApproval,
  listConstraints,
  updateConstraint,
} from '@/api/governance'
import {
  APPROVALS_KEY,
  PENDING_POLL_MS,
  useApproval,
  useBatchApprovalRules,
  useConstraints,
  useDecideApproval,
  usePendingApprovalCount,
  useSaveConstraint,
} from './useGovernanceQueries'

// 只替换请求出口；缓存失效的口径（哪些键跟着刷新）是这里的正题，走真的 QueryClient
vi.mock('@/api/governance', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/api/governance')>()),
  listConstraints: vi.fn(),
  countPendingApprovals: vi.fn(),
  getApproval: vi.fn(),
  createConstraint: vi.fn(),
  updateConstraint: vi.fn(),
  decideApproval: vi.fn(),
  batchApprovalRules: vi.fn(),
}))
const mList = listConstraints as unknown as ReturnType<typeof vi.fn>
const mCount = countPendingApprovals as unknown as ReturnType<typeof vi.fn>
const mGetApproval = getApproval as unknown as ReturnType<typeof vi.fn>
const mCreate = createConstraint as unknown as ReturnType<typeof vi.fn>
const mUpdate = updateConstraint as unknown as ReturnType<typeof vi.fn>
const mDecide = decideApproval as unknown as ReturnType<typeof vi.fn>
const mBatch = batchApprovalRules as unknown as ReturnType<typeof vi.fn>

function setup() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>
  return { qc, wrapper }
}

const constraint = (id: string): StandingConstraint => ({
  id,
  code: 'C1',
  body: '不得删除业务数据',
  enabled: true,
  created_at: '',
  updated_at: '',
})

const pendingApproval: ApprovalItem = {
  id: 'ap-1',
  task_id: 't-1',
  node_id: 'n-1',
  requested_by: 'executor',
  rule_code: 'H1',
  rule_name: '删除类请求',
  reason: '',
  status: 'pending',
  note: '',
  created_at: '',
  task_goal: '',
  task_active: true,
  task_source: 'direct',
}

/** 落定之后哪些查询被标脏：先种上数据，等 mutation 结束看 isInvalidated。 */
const seedKeys = (qc: QueryClient) => {
  for (const key of [APPROVALS_KEY, ['tasks'], ['conversations'], ['exploration'], ['overview']]) {
    qc.setQueryData(key as never, 'x' as never)
  }
}

describe('useGovernanceQueries 数据层', () => {
  beforeEach(() => {
    for (const m of [mList, mCount, mGetApproval, mCreate, mUpdate, mDecide, mBatch]) m.mockReset()
    mList.mockResolvedValue([constraint('1')])
  })

  it('约束与待批准数各自取自己的端点', async () => {
    mCount.mockResolvedValue(3)
    const { wrapper } = setup()
    const { result: constraints } = renderHook(() => useConstraints(), { wrapper })
    const { result: count } = renderHook(() => usePendingApprovalCount(), { wrapper })
    await waitFor(() => expect(constraints.current.data?.[0].id).toBe('1'))
    await waitFor(() => expect(count.current.data).toBe(3))
    expect(mList).toHaveBeenCalledTimes(1)
    expect(mCount).toHaveBeenCalledTimes(1)
  })

  it('一次审批的详情按 ID 现取，待批准的按固定间隔轮询、已决定的不再轮询', async () => {
    mGetApproval.mockResolvedValue(pendingApproval)
    const { qc, wrapper } = setup()
    const { result } = renderHook(() => useApproval('ap-1'), { wrapper })
    await waitFor(() => expect(result.current.data?.status).toBe('pending'))
    const query = qc.getQueryCache().find({ queryKey: [...APPROVALS_KEY, 'item', 'ap-1'] })
    const refetchInterval = (query?.options as { refetchInterval?: unknown }).refetchInterval as (
      q: { state: { data?: ApprovalItem } },
    ) => number | false
    expect(refetchInterval({ state: { data: pendingApproval } })).toBe(PENDING_POLL_MS)
    expect(refetchInterval({ state: { data: { ...pendingApproval, status: 'approved' } } })).toBe(false)
  })

  it('没有 ID 不取详情', () => {
    const { wrapper } = setup()
    renderHook(() => useApproval(undefined), { wrapper })
    expect(mGetApproval).not.toHaveBeenCalled()
  })

  it('约束没有编号走新建、有编号走更新；落定后约束列表缓存失效', async () => {
    mCreate.mockResolvedValue(constraint('2'))
    mUpdate.mockResolvedValue(constraint('1'))
    const { qc, wrapper } = setup()
    qc.setQueryData(['constraints'], [])
    const { result } = renderHook(() => useSaveConstraint(), { wrapper })
    await result.current.mutateAsync({ body: '新的约束', enabled: true })
    expect(mCreate).toHaveBeenCalledWith('新的约束', true)
    expect(mUpdate).not.toHaveBeenCalled()
    await waitFor(() =>
      expect(qc.getQueryCache().find({ queryKey: ['constraints'] })?.state.isInvalidated).toBe(true),
    )

    await result.current.mutateAsync({ id: '1', body: '改后的约束', enabled: false })
    expect(mUpdate).toHaveBeenCalledWith('1', '改后的约束', false)
  })

  it('一次决定落定后，审批连同它改动的任务、对话、探索图与概览一起失效', async () => {
    mDecide.mockResolvedValue(undefined)
    const { qc, wrapper } = setup()
    seedKeys(qc)
    const { result } = renderHook(() => useDecideApproval(), { wrapper })
    await result.current.mutateAsync({ id: 'ap-1', decision: 'approve', note: '', vetoAction: false })
    expect(mDecide).toHaveBeenCalledWith('ap-1', 'approve', '', false)
    for (const key of [APPROVALS_KEY, ['tasks'], ['conversations'], ['exploration'], ['overview']]) {
      expect(qc.getQueryCache().find({ queryKey: key as never })?.state.isInvalidated, `key=${key.join('/')}`).toBe(true)
    }
  })

  it('批量启停落定后审批规则列表缓存失效', async () => {
    mBatch.mockResolvedValue(2)
    const { qc, wrapper } = setup()
    qc.setQueryData(['approval-rules'], [])
    const { result } = renderHook(() => useBatchApprovalRules(), { wrapper })
    await result.current.mutateAsync({ ids: ['h1', 'h2'], action: 'enable' })
    expect(mBatch).toHaveBeenCalledWith(['h1', 'h2'], 'enable')
    await waitFor(() =>
      expect(qc.getQueryCache().find({ queryKey: ['approval-rules'] })?.state.isInvalidated).toBe(true),
    )
  })
})
