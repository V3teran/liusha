import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  ACTIVE_TASK_LIMIT,
  OVERVIEW_REFRESH_MS,
  useActiveTasks,
  useOverviewHealth,
  useOverviewSnapshot,
} from './useOverviewQueries'
import { getOverview, getOverviewHealth, type OverviewSnapshot } from '@/api/overview'
import { listTasks } from '@/api/tasks'

vi.mock('@/api/overview', () => ({
  viewerTimeZone: vi.fn(() => 'Asia/Shanghai'),
  getOverview: vi.fn(async () => SNAPSHOT),
  getOverviewHealth: vi.fn(async () => ({ runner: { state: 'ok', instances: [] } })),
}))
vi.mock('@/api/tasks', () => ({ listTasks: vi.fn(async () => ({ items: [], total: 0 })) }))

const SNAPSHOT: OverviewSnapshot = {
  generated_at: '2026-06-10T08:00:00Z',
  window: { days: 14, since: '2026-05-27' },
  tasks: { running: 1, paused: 0, pending_approvals: 0 },
  findings: { open: {}, daily: [], classes: [] },
  usage: { daily: [] },
  targets: [],
}

describe('useOverviewQueries 概览数据层', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.mocked(getOverview).mockClear()
    vi.mocked(getOverviewHealth).mockClear()
    vi.mocked(listTasks).mockClear()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  // 假定时器下 waitFor 自己的定时器也走不进：用推进 0ms 把挂载后的首取冲出来
  const settle = () => vi.advanceTimersByTimeAsync(0)

  function mountAll() {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    let snapshot: OverviewSnapshot | undefined
    function Probe() {
      snapshot = useOverviewSnapshot(14).data
      useOverviewHealth()
      useActiveTasks()
      return null
    }
    render(
      <QueryClientProvider client={client}>
        <Probe />
      </QueryClientProvider>,
    )
    return { client, snapshot: () => snapshot }
  }

  it('快照按查看者的时区与时间窗取，查询键带着它们（缓存与刷新同口径）', async () => {
    const { client, snapshot } = mountAll()
    await settle()
    await settle()
    expect(snapshot()).toBe(SNAPSHOT)
    expect(getOverview).toHaveBeenCalledWith('Asia/Shanghai', 14)
    const keys = client.getQueryCache().getAll().map((q) => q.queryKey)
    expect(keys).toContainEqual(['overview', 'snapshot', 'Asia/Shanghai', 14])
    expect(keys).toContainEqual(['overview', 'health'])
    expect(keys).toContainEqual(['overview', 'active-tasks'])
  })

  it('停在页面上时每 30 秒自己刷新一次（三个查询同频）', async () => {
    mountAll()
    await settle()
    await settle()
    await settle()
    expect(getOverview).toHaveBeenCalledTimes(1)
    expect(getOverviewHealth).toHaveBeenCalledTimes(1)
    expect(listTasks).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(OVERVIEW_REFRESH_MS)
    expect(getOverview).toHaveBeenCalledTimes(2)
    expect(getOverviewHealth).toHaveBeenCalledTimes(2)
    expect(listTasks).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(OVERVIEW_REFRESH_MS)
    expect(getOverview).toHaveBeenCalledTimes(3)
  })

  it('进行中的任务复用任务列表接口，只取第一页的前 ACTIVE_TASK_LIMIT 条', async () => {
    mountAll()
    await settle()
    await settle()
    expect(listTasks).toHaveBeenCalledWith(1, ACTIVE_TASK_LIMIT, { status: 'active' })
  })
})
