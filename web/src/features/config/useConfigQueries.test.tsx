import { act, renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { listAgentsPaged, listScenariosPaged, listSkillsPaged } from '@/api/config'
import { useAgentsPagedList, useScenariosPagedList, useSkillsPagedList } from './useConfigQueries'

vi.mock('@/api/config', () => ({
  listAgentsPaged: vi.fn(),
  listSkillsPaged: vi.fn(),
  listScenariosPaged: vi.fn(),
}))

const mAgents = vi.mocked(listAgentsPaged)
const mSkills = vi.mocked(listSkillsPaged)
const mScenarios = vi.mocked(listScenariosPaged)

function wrapper(children: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}

async function renderAgents() {
  const h = renderHook(() => useAgentsPagedList(), { wrapper: (p) => wrapper(p.children) })
  await waitFor(() => expect(h.result.current.loading).toBe(false))
  return h
}

describe('useConfigQueries 分页列表句柄', () => {
  beforeEach(() => {
    mAgents.mockReset()
    mSkills.mockReset()
    mScenarios.mockReset()
  })

  it('挂载按第 1 页、缺省条数取智能体列表并映射 items/total', async () => {
    mAgents.mockResolvedValue({ agents: [{ code: 'planner' }], total: 7 } as never)
    const h = await renderAgents()
    expect(mAgents).toHaveBeenCalledWith(1, 50, '')
    expect(h.result.current.rows).toEqual([{ code: 'planner' }])
    expect(h.result.current.total).toBe(7)
    expect(h.result.current.totalPages).toBe(1)
    expect(h.result.current.error).toBe('')
  })

  it('翻页按新页码取数', async () => {
    mAgents.mockResolvedValue({ agents: [], total: 120 } as never)
    const h = await renderAgents()
    act(() => h.result.current.setPage(3))
    await waitFor(() => expect(mAgents).toHaveBeenCalledWith(3, 50, ''))
    expect(h.result.current.page).toBe(3)
  })

  it('换每页条数回到第 1 页', async () => {
    mAgents.mockResolvedValue({ agents: [], total: 120 } as never)
    const h = await renderAgents()
    act(() => h.result.current.setSize(20))
    await waitFor(() => expect(mAgents).toHaveBeenCalledWith(1, 20, ''))
  })

  it('回车搜索：未生效的词立即生效并回到第 1 页', async () => {
    mAgents.mockResolvedValue({ agents: [], total: 250 } as never)
    const h = await renderAgents()
    act(() => h.result.current.setPage(4))
    await waitFor(() => expect(h.result.current.page).toBe(4))
    act(() => h.result.current.setQuery('xss'))
    act(() => h.result.current.search())
    await waitFor(() => expect(mAgents).toHaveBeenCalledWith(1, 50, 'xss'))
  })

  it('删除末页最后一项后总页数缩水，页码夹紧重取', async () => {
    // 130 条 3 页；翻到第 3 页后总数缩成 60（2 页）
    mAgents.mockResolvedValueOnce({ agents: [], total: 130 } as never)
    mAgents.mockResolvedValue({ agents: [], total: 60 } as never)
    const h = await renderAgents()
    act(() => h.result.current.setPage(3))
    await waitFor(() => expect(h.result.current.page).toBe(2))
    await waitFor(() => expect(mAgents).toHaveBeenLastCalledWith(2, 50, ''))
  })

  it('取数失败把原因写进 error', async () => {
    mAgents.mockRejectedValue(new Error('服务返回 500'))
    const h = renderHook(() => useAgentsPagedList(), { wrapper: (p) => wrapper(p.children) })
    await waitFor(() => expect(h.result.current.error).toContain('服务返回 500'))
  })

  it('技能与场景列表各按自己的资源取数映射', async () => {
    mSkills.mockResolvedValue({ skills: [{ code: 's1' }], total: 3 } as never)
    mScenarios.mockResolvedValue({ scenarios: [{ code: 'c1' }], total: 4 } as never)
    const hs = renderHook(() => useSkillsPagedList(), { wrapper: (p) => wrapper(p.children) })
    const hc = renderHook(() => useScenariosPagedList(), { wrapper: (p) => wrapper(p.children) })
    await waitFor(() => expect(hs.result.current.rows).toEqual([{ code: 's1' }]))
    await waitFor(() => expect(hc.result.current.rows).toEqual([{ code: 'c1' }]))
    expect(mSkills).toHaveBeenCalledWith(1, 50, '')
    expect(mScenarios).toHaveBeenCalledWith(1, 50, '')
  })
})
