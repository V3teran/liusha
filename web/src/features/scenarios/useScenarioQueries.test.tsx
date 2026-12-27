import { act, renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getScenario, listDeletedScenarios, listScenarios } from '@/api/config'
import type { ScenarioDetail } from '@/api/types'
import { SCENARIOS_KEY, useDeletedScenarios, useScenarioDetail, useScenarioOptions } from './useScenarioQueries'

vi.mock('@/api/config', () => ({
  listScenarios: vi.fn(),
  listDeletedScenarios: vi.fn(),
  getScenario: vi.fn(),
}))

const mList = listScenarios as unknown as ReturnType<typeof vi.fn>
const mDeleted = listDeletedScenarios as unknown as ReturnType<typeof vi.fn>
const mGet = getScenario as unknown as ReturnType<typeof vi.fn>

function scenarioDetail(code: string): ScenarioDetail {
  return {
    scenario: { code, name: 'CTF', description: '', body: '正文', enabled: true, is_builtin: true, is_default: false },
    defaults: null,
    overrides: {},
    shadows_builtin: false,
  }
}

beforeEach(() => {
  vi.clearAllMocks()
})

describe('useScenarioQueries 场景的服务端数据', () => {
  it('useScenarioOptions 取全部场景（列表与选择框共用缓存）', async () => {
    mList.mockResolvedValue([{ code: 'ctf', name: 'CTF' }])
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const { result } = renderHook(() => useScenarioOptions(), {
      wrapper: ({ children }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>,
    })
    await waitFor(() => expect(result.current.data).toEqual([{ code: 'ctf', name: 'CTF' }]))
    expect(qc.getQueryState([...SCENARIOS_KEY, 'options'])).toBeTruthy()
  })

  it('useDeletedScenarios 取被删除、可恢复的内置场景', async () => {
    mDeleted.mockResolvedValue([{ code: 'old', name: '旧场景' }])
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const { result } = renderHook(() => useDeletedScenarios(), {
      wrapper: ({ children }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>,
    })
    await waitFor(() => expect(result.current.data).toEqual([{ code: 'old', name: '旧场景' }]))
    expect(mDeleted).toHaveBeenCalledTimes(1)
  })

  it('useScenarioDetail：code 为空不发请求', async () => {
    mGet.mockImplementation(async (code: string) => scenarioDetail(code))
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const { result, rerender } = renderHook(({ code }: { code: string }) => useScenarioDetail(code), {
      initialProps: { code: '' },
      wrapper: ({ children }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>,
    })
    await act(async () => new Promise((r) => setTimeout(r, 10)))
    expect(mGet).not.toHaveBeenCalled()
    rerender({ code: 'ctf' })
    await waitFor(() => expect(mGet).toHaveBeenCalledWith('ctf'))
    await waitFor(() => expect(result.current.data?.scenario.code).toBe('ctf'))
  })

  it('useScenarioDetail：详情按 code 各占一个键', async () => {
    mGet.mockImplementation(async (code: string) => scenarioDetail(code))
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const { result, rerender } = renderHook(({ code }: { code: string }) => useScenarioDetail(code), {
      initialProps: { code: 'ctf' },
      wrapper: ({ children }) => <QueryClientProvider client={qc}>{children}</QueryClientProvider>,
    })
    await waitFor(() => expect(result.current.data?.scenario.code).toBe('ctf'))
    rerender({ code: 'pentest' })
    await waitFor(() => expect(result.current.data?.scenario.code).toBe('pentest'))
    expect(mGet).toHaveBeenCalledTimes(2)
  })
})
