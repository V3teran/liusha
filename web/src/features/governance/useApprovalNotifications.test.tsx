import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { countPendingApprovals } from '@/api/governance'
import { APPROVALS_KEY, usePendingApprovalCount } from './useGovernanceQueries'
import { useApprovalNotifications } from './useApprovalNotifications'

vi.mock('@/api/governance', () => ({ countPendingApprovals: vi.fn() }))
const mCount = countPendingApprovals as unknown as ReturnType<typeof vi.fn>

const COUNT_KEY = [...APPROVALS_KEY, 'count']

// 浏览器的系统通知：记下每一次构造，不真的弹
class FakeNotification {
  static permission = 'granted'
  static instances: FakeNotification[] = []
  title: string
  options?: NotificationOptions
  onclick: (() => void) | null = null
  constructor(title: string, options?: NotificationOptions) {
    this.title = title
    this.options = options
    FakeNotification.instances.push(this)
  }
}

function setup() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>
  return { qc, wrapper }
}

const dataOf = (qc: QueryClient) => qc.getQueryCache().find({ queryKey: COUNT_KEY })?.state.data

describe('审批的桌面通知', () => {
  beforeEach(() => {
    mCount.mockReset().mockResolvedValue(0)
    FakeNotification.instances = []
    vi.stubGlobal('Notification', FakeNotification)
    localStorage.setItem('liusha.approval-notifications', '1')
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
    localStorage.removeItem('liusha.approval-notifications')
  })

  it('浏览器禁止存储时默认关闭，手动开关仍在本窗口生效', async () => {
    vi.resetModules()
    const { useApprovalNotificationSetting } = await import('./useApprovalNotifications')
    const blocked = () => { throw new DOMException('denied', 'SecurityError') }
    vi.spyOn(localStorage, 'getItem').mockImplementation(blocked)
    vi.spyOn(localStorage, 'setItem').mockImplementation(blocked)
    const { result } = renderHook(() => useApprovalNotificationSetting())
    expect(result.current.enabled).toBe(false)
    await act(async () => { await result.current.set(true) })
    expect(result.current.enabled).toBe(true)
    await act(async () => { await result.current.set(false) })
    expect(result.current.enabled).toBe(false)
  })

  it('待批准数在标签页退到后台时照常轮询：桌面通知正是在后台才用得上（查询库缺省后台不轮询）', async () => {
    const { qc, wrapper } = setup()
    const { result } = renderHook(() => usePendingApprovalCount(), { wrapper })
    await waitFor(() => expect(result.current.data).toBe(0))
    const options = qc.getQueryCache().find({ queryKey: COUNT_KEY })?.options as
      | { refetchInterval?: unknown; refetchIntervalInBackground?: boolean }
      | undefined
    expect(options?.refetchInterval).toBe(15_000)
    expect(options?.refetchIntervalInBackground).toBe(true)
  })

  it('通知开着、标签页在后台、待批准数变多：弹一条通知，写明总数', async () => {
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)
    const { qc, wrapper } = setup()
    renderHook(() => useApprovalNotifications(), { wrapper })
    await waitFor(() => expect(dataOf(qc)).toBe(0))
    expect(FakeNotification.instances).toHaveLength(0)

    mCount.mockResolvedValue(2)
    await act(async () => {
      await qc.refetchQueries({ queryKey: COUNT_KEY })
    })
    await waitFor(() => expect(dataOf(qc)).toBe(2))

    await waitFor(() => expect(FakeNotification.instances).toHaveLength(1))
    expect(FakeNotification.instances[0].title).toBe('有新的审批待批准')
    expect(FakeNotification.instances[0].options).toEqual({ body: '待批准 2 项', tag: 'liusha-approvals' })
  })

  it('页面在前台时不弹：人就看着控制台，收件箱与角标已经在说', async () => {
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    const { qc, wrapper } = setup()
    renderHook(() => useApprovalNotifications(), { wrapper })
    await waitFor(() => expect(dataOf(qc)).toBe(0))

    mCount.mockResolvedValue(3)
    await act(async () => {
      await qc.refetchQueries({ queryKey: COUNT_KEY })
    })
    expect(FakeNotification.instances).toHaveLength(0)
  })

  it('通知没打开时不弹', async () => {
    localStorage.setItem('liusha.approval-notifications', '0')
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)
    const { qc, wrapper } = setup()
    renderHook(() => useApprovalNotifications(), { wrapper })
    await waitFor(() => expect(dataOf(qc)).toBe(0))

    mCount.mockResolvedValue(3)
    await act(async () => {
      await qc.refetchQueries({ queryKey: COUNT_KEY })
    })
    expect(FakeNotification.instances).toHaveLength(0)
  })

  it('数量没变多（处理掉了几条、或没变）不弹', async () => {
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)
    const { qc, wrapper } = setup()
    renderHook(() => useApprovalNotifications(), { wrapper })
    await waitFor(() => expect(dataOf(qc)).toBe(0))

    mCount.mockResolvedValue(0)
    await act(async () => {
      await qc.refetchQueries({ queryKey: COUNT_KEY })
    })
    expect(FakeNotification.instances).toHaveLength(0)
  })
})
