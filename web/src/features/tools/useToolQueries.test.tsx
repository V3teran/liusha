import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { assignTool, getTool, listTools } from '@/api/config'
import type { ToolDetail } from '@/api/types'
import { toolKeys, useAssignTool, useToolDetail, useToolList } from './useToolQueries'

vi.mock('@/api/config', () => ({
  listTools: vi.fn(),
  getTool: vi.fn(),
  assignTool: vi.fn(),
}))
const mocked = {
  list: vi.mocked(listTools),
  get: vi.mocked(getTool),
  assign: vi.mocked(assignTool),
}

const DETAIL: ToolDetail = {
  tool: {
    name: 'nmap',
    kind: 'cli',
    category: 'recon',
    category_name: '侦察',
    description: '端口扫描。',
    sort_order: 1,
    availability: 'available',
  },
  agents: [
    { code: 'planner', name: '规划', involved: false },
    { code: 'executor', name: '执行', involved: true },
  ],
}

beforeEach(() => {
  vi.clearAllMocks()
  mocked.list.mockResolvedValue({ tools: [DETAIL.tool], total: 1 })
  mocked.get.mockResolvedValue(DETAIL)
})

function mount<T>(hook: () => T) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>
  const view = renderHook(hook, { wrapper })
  return { client, view }
}

describe('useToolQueries 取数', () => {
  it('工具目录按种类与搜索词取数，空值不落参数', async () => {
    const { view } = mount(() => useToolList('', ''))
    await waitFor(() => expect(view.result.current.isSuccess).toBe(true))
    expect(mocked.list).toHaveBeenCalledWith({})

    const { view: view2 } = mount(() => useToolList('cli', 'nmap'))
    await waitFor(() => expect(view2.result.current.isSuccess).toBe(true))
    expect(mocked.list).toHaveBeenCalledWith({ kind: 'cli', search: 'nmap' })
  })

  it('详情按名字取数；名字为空不发请求', async () => {
    const { view } = mount(() => useToolDetail('nmap'))
    await waitFor(() => expect(view.result.current.isSuccess).toBe(true))
    expect(mocked.get).toHaveBeenCalledWith('nmap')
    expect(view.result.current.data?.tool.name).toBe('nmap')

    const { view: idle } = mount(() => useToolDetail(null))
    expect(idle.result.current.fetchStatus).toBe('idle')
    expect(mocked.get).toHaveBeenCalledTimes(1) // 只算上面那次
  })
})

describe('useAssignTool 乐观装配', () => {
  const seed = (client: QueryClient, involved = false) =>
    client.setQueryData<ToolDetail>(toolKeys.detail('nmap'), {
      ...DETAIL,
      agents: DETAIL.agents.map((a) => (a.code === 'planner' ? { ...a, involved } : a)),
    })

  it('写入先翻本地缓存（点击即变），成功后按服务端事实刷新', async () => {
    // 详情查询挂着自己的观察者：onSettled 的失效才会真的触发重取（缓存无人订阅时不重取）
    const { client, view } = mount(() => ({ detail: useToolDetail('nmap'), assign: useAssignTool() }))
    await waitFor(() => expect(view.result.current.detail.data?.tool.name).toBe('nmap'))
    expect(view.result.current.detail.data?.agents.find((a) => a.code === 'planner')?.involved).toBe(false)

    // 服务端写入挂住不落：观察乐观窗口（点击即变）
    let settleAssign!: () => void
    mocked.assign.mockImplementation(() => new Promise((res) => (settleAssign = () => res(undefined))))

    act(() => view.result.current.assign.mutate({ tool: 'nmap', code: 'planner', involved: true }))
    // 冲一拍宏任务，让 react-query 的批量通知落地（onMutate 的取消与预写在其中）
    await act(async () => { await new Promise((r) => setTimeout(r, 20)) })
    // 乐观预写先翻观察者看到的数据，缓存里同一份
    expect(view.result.current.detail.data?.agents.find((a) => a.code === 'planner')?.involved).toBe(true)
    expect(client.getQueryData<ToolDetail>(toolKeys.detail('nmap'))?.agents.find((a) => a.code === 'planner')?.involved).toBe(true)

    // 写入落定：onSettled 失效详情，按服务端权威值重取（本测试里权威值仍是未装配）
    act(() => settleAssign())
    await waitFor(() => expect(mocked.get.mock.calls.length).toBeGreaterThanOrEqual(2))
    await waitFor(() => expect(view.result.current.detail.data?.agents.find((a) => a.code === 'planner')?.involved).toBe(false))
  })

  it('只动被操作的那个智能体，同一工具详情里的其它成员不受影响', async () => {
    const { client, view } = mount(() => useAssignTool())
    seed(client)
    mocked.assign.mockResolvedValue(undefined)

    act(() => view.result.current.mutate({ tool: 'nmap', code: 'planner', involved: true }))
    await act(async () => {})
    const mid = client.getQueryData<ToolDetail>(toolKeys.detail('nmap'))
    expect(mid?.agents.find((a) => a.code === 'executor')?.involved).toBe(true) // 原样
  })

  it('写入失败回滚该工具的装配态（不把失败装成成功）', async () => {
    const { client, view } = mount(() => useAssignTool())
    seed(client)
    let reject!: (e: unknown) => void
    mocked.assign.mockImplementation(() => new Promise((_, rej) => (reject = rej)))

    act(() => view.result.current.mutate({ tool: 'nmap', code: 'planner', involved: true }))
    await act(async () => {})
    expect(client.getQueryData<ToolDetail>(toolKeys.detail('nmap'))?.agents.find((a) => a.code === 'planner')?.involved).toBe(true)

    await act(async () => {
      reject(new Error('写入失败'))
    })
    await waitFor(() => expect(view.result.current.isError).toBe(true))
    expect(client.getQueryData<ToolDetail>(toolKeys.detail('nmap'))?.agents.find((a) => a.code === 'planner')?.involved).toBe(false)
  })
})
