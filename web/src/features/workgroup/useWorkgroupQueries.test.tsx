import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import type { Message } from '@/api/types'
import { ApiError } from '@/api/client'
import type { Workgroup } from '@/api/workgroup'
import { deleteAnnouncement, getWorkgroup, putAnnouncement } from '@/api/workgroup'
import { listApprovals } from '@/api/governance'
import { useAnnouncementChange, useAwaitingApprovers, useWorkgroupQuery, workgroupKey } from './useWorkgroupQueries'

vi.mock('@/api/workgroup', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/api/workgroup')>()),
  getWorkgroup: vi.fn(),
  putAnnouncement: vi.fn(),
  deleteAnnouncement: vi.fn(),
}))
vi.mock('@/api/governance', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/api/governance')>()),
  listApprovals: vi.fn(),
}))
const mGet = getWorkgroup as unknown as ReturnType<typeof vi.fn>
const mPut = putAnnouncement as unknown as ReturnType<typeof vi.fn>
const mDelete = deleteAnnouncement as unknown as ReturnType<typeof vi.fn>
const mListApprovals = listApprovals as unknown as ReturnType<typeof vi.fn>

function setup() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>
  return { qc, wrapper }
}

const group = (over: Partial<Workgroup> = {}): Workgroup =>
  ({
    owner: 'admin',
    owner_duty: '群主下发任务。',
    can_manage: true,
    members: [],
    announcement: null,
    version: 1,
    ...over,
  }) as Workgroup

// 时间线事件消息只关心 conversation_id 与 metadata 的 kind / version（其余字段与公告刷新无关）
const message = (over: Record<string, unknown> = {}): Message =>
  ({ seq: 1, conversation_id: 'c-1', role: 'user', kind: 'event', content: '', metadata: {}, created_at: '', ...over }) as unknown as Message
const announcementEvent = (version: number, conversationId = 'c-1'): Message =>
  message({ conversation_id: conversationId, metadata: { kind: 'announcement', version } })

describe('useWorkgroupQueries 工作群数据层', () => {
  beforeEach(() => {
    mGet.mockReset().mockResolvedValue(group())
    mPut.mockReset().mockResolvedValue({ version: 2 })
    mDelete.mockReset().mockResolvedValue({ version: 2 })
    mListApprovals.mockReset().mockResolvedValue({ approvals: [], total: 0 })
  })

  it('按会话取工作群并给出上下文；没有会话不取、也没有上下文', async () => {
    const { wrapper } = setup()
    const { result } = renderHook(() => useWorkgroupQuery('c-1', []), { wrapper })
    await waitFor(() => expect(result.current.query.data?.owner).toBe('admin'))
    expect(result.current.context).toEqual({ id: 'c-1', group: group() })
    expect(mGet).toHaveBeenCalledWith('c-1')

    const none = renderHook(() => useWorkgroupQuery('', []), { wrapper })
    expect(none.result.current.context).toBeNull()
    expect(mGet).toHaveBeenCalledTimes(1)
  })

  it('本会话最新公告事件比缓存新：失效缓存重新取（补拉可能按序号插入旧消息，末条未必是最新公告）', async () => {
    const { wrapper } = setup()
    const { result } = renderHook(() => useWorkgroupQuery('c-1', [announcementEvent(2)]), { wrapper })
    await waitFor(() => expect(result.current.query.data).toBeTruthy())
    await waitFor(() => expect(mGet).toHaveBeenCalledTimes(2))
  })

  it('公告事件不比缓存新（同一版本）就不刷新', async () => {
    const { wrapper } = setup()
    const { result } = renderHook(() => useWorkgroupQuery('c-1', [announcementEvent(1)]), { wrapper })
    await waitFor(() => expect(result.current.query.data).toBeTruthy())
    await act(async () => {})
    expect(mGet).toHaveBeenCalledTimes(1)
  })

  it('别的会话的公告事件与本群无关', async () => {
    const { wrapper } = setup()
    const { result } = renderHook(() => useWorkgroupQuery('c-1', [announcementEvent(9, 'c-2')]), { wrapper })
    await waitFor(() => expect(result.current.query.data).toBeTruthy())
    await act(async () => {})
    expect(mGet).toHaveBeenCalledTimes(1)
  })

  it('工作群还没取到时事件先不动缓存，取到之后再按版本决定', async () => {
    let release: (g: Workgroup) => void = () => {}
    mGet.mockImplementationOnce(() => new Promise<Workgroup>((resolve) => (release = resolve)))
    const { wrapper } = setup()
    const { result } = renderHook(() => useWorkgroupQuery('c-1', [announcementEvent(5)]), { wrapper })
    await act(async () => {})
    expect(mGet).toHaveBeenCalledTimes(1) // 还在加载，不刷新

    await act(async () => {
      release(group({ version: 1 }))
    })
    await waitFor(() => expect(result.current.query.data?.version).toBe(1))
    await waitFor(() => expect(mGet).toHaveBeenCalledTimes(2)) // 版本 5 比缓存新，刷新
  })

  it('等审批的申请方集合：任务进行中才取，没有任务或不在跑不取', async () => {
    mListApprovals.mockResolvedValue({ approvals: [{ requested_by: 'executor' }, { requested_by: 'evaluator' }], total: 2 })
    const { wrapper } = setup()
    const running = renderHook(() => useAwaitingApprovers('t-1', true), { wrapper })
    await waitFor(() => expect(running.result.current.data).toEqual(new Set(['executor', 'evaluator'])))
    expect(mListApprovals).toHaveBeenCalledWith({ status: 'pending', task: 't-1', limit: 100 })

    renderHook(() => useAwaitingApprovers('t-1', false), { wrapper })
    renderHook(() => useAwaitingApprovers(null, true), { wrapper })
    expect(mListApprovals).toHaveBeenCalledTimes(1)
  })

  it('公告的发布与删除按内容是否为空分流，都带着它依据的版本；落定后刷新缓存', async () => {
    const { qc, wrapper } = setup()
    qc.setQueryData(workgroupKey('c-1'), group())
    const { result } = renderHook(() => useAnnouncementChange('c-1'), { wrapper })
    await result.current.mutateAsync({ content: '新的公告', version: 3 })
    expect(mPut).toHaveBeenCalledWith('c-1', '新的公告', 3)
    await waitFor(() => expect(qc.getQueryCache().find({ queryKey: workgroupKey('c-1') })?.state.isInvalidated).toBe(true))

    qc.setQueryData(workgroupKey('c-1'), group())
    await result.current.mutateAsync({ content: null, version: 4 })
    expect(mDelete).toHaveBeenCalledWith('c-1', 4)
    await waitFor(() => expect(qc.getQueryCache().find({ queryKey: workgroupKey('c-1') })?.state.isInvalidated).toBe(true))
  })

  it('保存撞上版本冲突（409）也把缓存换成最新：失败的一侧要看到别人的新版本；别的错误不刷新', async () => {
    const { qc, wrapper } = setup()
    qc.setQueryData(workgroupKey('c-1'), group())
    const { result } = renderHook(() => useAnnouncementChange('c-1'), { wrapper })

    mPut.mockRejectedValueOnce(new ApiError('PUT', 409, '公告已被别人更新'))
    await expect(result.current.mutateAsync({ content: '草稿', version: 1 })).rejects.toThrow()
    await waitFor(() => expect(qc.getQueryCache().find({ queryKey: workgroupKey('c-1') })?.state.isInvalidated).toBe(true))

    qc.setQueryData(workgroupKey('c-1'), group())
    mPut.mockRejectedValueOnce(new ApiError('PUT', 500, '服务忙'))
    await expect(result.current.mutateAsync({ content: '草稿', version: 1 })).rejects.toThrow()
    await act(async () => {})
    expect(qc.getQueryCache().find({ queryKey: workgroupKey('c-1') })?.state.isInvalidated).toBe(false)
  })
})
