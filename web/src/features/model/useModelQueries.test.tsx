import { act, renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import {
  clearPool,
  clearRetrievalKey,
  deleteProvider,
  diagnoseProvider,
  diagnoseRetrievalModel,
  getRetrievalModel,
  listPools,
  listProviderModels,
  listProviders,
  savePool,
  saveProvider,
  saveRetrievalModel,
} from '@/api/models'
import type { PoolMemberConfig, ProviderConfig } from '@/api/types'
import {
  modelKeys,
  useClearRetrievalModel,
  useDeleteProvider,
  useDiagnoseProvider,
  useDiagnoseRetrievalModel,
  useListProviderModels,
  usePools,
  useProviders,
  useRetrievalModel,
  useSavePool,
  useSaveProvider,
  useSaveRetrievalModel,
} from './useModelQueries'

vi.mock('@/api/models', () => ({
  listProviders: vi.fn(),
  saveProvider: vi.fn(),
  deleteProvider: vi.fn(),
  listPools: vi.fn(),
  savePool: vi.fn(),
  clearPool: vi.fn(),
  getRetrievalModel: vi.fn(),
  saveRetrievalModel: vi.fn(),
  clearRetrievalKey: vi.fn(),
  diagnoseRetrievalModel: vi.fn(),
  diagnoseProvider: vi.fn(),
  listProviderModels: vi.fn(),
}))

const mListProviders = vi.mocked(listProviders)
const mSaveProvider = vi.mocked(saveProvider)
const mDeleteProvider = vi.mocked(deleteProvider)
const mListPools = vi.mocked(listPools)
const mSavePool = vi.mocked(savePool)
const mClearPool = vi.mocked(clearPool)
const mGetRetrieval = vi.mocked(getRetrievalModel)
const mSaveRetrieval = vi.mocked(saveRetrievalModel)
const mClearRetrievalKey = vi.mocked(clearRetrievalKey)
const mDiagnoseProvider = vi.mocked(diagnoseProvider)
const mDiagnoseRetrieval = vi.mocked(diagnoseRetrievalModel)
const mListProviderModels = vi.mocked(listProviderModels)

function deferred<T>() {
  let resolve!: (v: T) => void
  let reject!: (e: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

describe('useModelQueries 模型配置数据层', () => {
  let qc: QueryClient
  const wrapper = (p: { children: ReactNode }) => <QueryClientProvider client={qc}>{p.children}</QueryClientProvider>

  beforeEach(() => {
    vi.clearAllMocks()
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  })

  it('providers 与池的全景查询各按各自的键取数', async () => {
    const provider = { code: 'p1' } as ProviderConfig
    const pools = { pools: [{ role: 'planner', members: [] }] }
    mListProviders.mockResolvedValue([provider])
    mListPools.mockResolvedValue(pools)
    const h = renderHook(() => ({ providers: useProviders(), pools: usePoolsData() }), { wrapper })
    await waitFor(() => expect(h.result.current.providers.isSuccess).toBe(true))
    await waitFor(() => expect(h.result.current.pools.isSuccess).toBe(true))
    expect(h.result.current.providers.data).toEqual([provider])
    expect(h.result.current.pools.data).toEqual(pools)
    // 两个查询共享 ['models'] 前缀下的各自键
    expect(qc.getQueryData(modelKeys.providers)).toEqual([provider])
    expect(qc.getQueryData(modelKeys.pools)).toEqual(pools)
  })

  it('保存 provider：按 (provider, isNew) 提交，成功后失效模型配置缓存', async () => {
    const provider = { code: 'p1' } as ProviderConfig
    qc.setQueryData(modelKeys.providers, [])
    mSaveProvider.mockResolvedValue({ provider } as never)
    const h = renderHook(() => useSaveProvider(), { wrapper })
    await act(async () => {
      h.result.current.mutate({ provider, isNew: true })
    })
    await waitFor(() => expect(h.result.current.isSuccess).toBe(true))
    expect(mSaveProvider).toHaveBeenCalledWith(provider, true)
    expect(qc.getQueryState(modelKeys.providers)?.isInvalidated).toBe(true)
  })

  it('删除 provider 成功后同样失效模型配置缓存', async () => {
    mDeleteProvider.mockResolvedValue(undefined)
    qc.setQueryData(modelKeys.providers, [])
    const h = renderHook(() => useDeleteProvider(), { wrapper })
    await act(async () => {
      h.result.current.mutate('p1')
    })
    await waitFor(() => expect(h.result.current.isSuccess).toBe(true))
    expect(mDeleteProvider).toHaveBeenCalledWith('p1')
    expect(qc.getQueryState(modelKeys.providers)?.isInvalidated).toBe(true)
  })

  it('保存池：有成员走整份替换，空成员走清空', async () => {
    const members: PoolMemberConfig[] = [{ provider_code: 'a', tier: 1 }]
    mSavePool.mockResolvedValue(undefined as never)
    mClearPool.mockResolvedValue(undefined)
    const h = renderHook(() => useSavePool(), { wrapper })
    await act(async () => {
      h.result.current.mutate({ role: 'planner', members })
    })
    await waitFor(() => expect(h.result.current.isSuccess).toBe(true))
    expect(mSavePool).toHaveBeenCalledWith('planner', members)
    await act(async () => {
      h.result.current.mutate({ role: 'planner', members: [] })
    })
    await waitFor(() => expect(h.result.current.isSuccess).toBe(true))
    expect(mClearPool).toHaveBeenCalledWith('planner')
  })

  it('保存池先乐观写缓存：请求在途时池成员立即可见', async () => {
    qc.setQueryData(modelKeys.pools, { pools: [{ role: 'planner', members: [{ provider_code: 'a', tier: 1 }] }] })
    const d = deferred<void>()
    mSavePool.mockReturnValue(d.promise as never)
    const h = renderHook(() => useSavePool(), { wrapper })
    await act(async () => {
      h.result.current.mutate({ role: 'planner', members: [{ provider_code: 'b', tier: 1 }] })
      await Promise.resolve()
    })
    const cached = qc.getQueryData(modelKeys.pools) as { pools: { role: string; members: PoolMemberConfig[] }[] }
    expect(cached.pools.find((p) => p.role === 'planner')?.members).toEqual([{ provider_code: 'b', tier: 1 }])
    await act(async () => {
      d.resolve()
    })
    await waitFor(() => expect(h.result.current.isSuccess).toBe(true))
  })

  it('保存池失败回滚到先前的池', async () => {
    const prev = { pools: [{ role: 'planner', members: [{ provider_code: 'a', tier: 1 }] }] }
    qc.setQueryData(modelKeys.pools, prev)
    const d = deferred<void>()
    mSavePool.mockReturnValue(d.promise as never)
    const h = renderHook(() => useSavePool(), { wrapper })
    await act(async () => {
      h.result.current.mutate({ role: 'planner', members: [{ provider_code: 'b', tier: 1 }] })
      await Promise.resolve()
    })
    await act(async () => {
      d.reject(new Error('服务返回 409'))
    })
    await waitFor(() => expect(h.result.current.isError).toBe(true))
    expect(qc.getQueryData(modelKeys.pools)).toEqual(prev)
  })

  it('保存检索模型成功后失效模型与知识库状态缓存', async () => {
    mSaveRetrieval.mockResolvedValue({} as never)
    qc.setQueryData(modelKeys.retrieval, {})
    qc.setQueryData(['corpus', 'status'], {})
    const h = renderHook(() => useSaveRetrievalModel(), { wrapper })
    await act(async () => {
      h.result.current.mutate({ protocol: 'openai_chat_completions', base_url: 'https://x', model: 'm' } as never)
    })
    await waitFor(() => expect(h.result.current.isSuccess).toBe(true))
    expect(qc.getQueryState(modelKeys.retrieval)?.isInvalidated).toBe(true)
    expect(qc.getQueryState(['corpus', 'status'])?.isInvalidated).toBe(true)
  })

  it('检索模型与实测入口各按各自的 API 函数取数', async () => {
    mGetRetrieval.mockResolvedValue({ model: 'm' } as never)
    mDiagnoseProvider.mockResolvedValue({ ok: true } as never)
    mDiagnoseRetrieval.mockResolvedValue({ ok: true } as never)
    mListProviderModels.mockResolvedValue([] as never)
    const h1 = renderHook(() => useRetrievalData(), { wrapper })
    await waitFor(() => expect(h1.result.current.isSuccess).toBe(true))
    expect(mGetRetrieval).toHaveBeenCalledOnce()
    const h2 = renderHook(() => useDiagnoseProvider(), { wrapper })
    await act(async () => {
      h2.result.current.mutate({ type: 'openai_chat_completions' } as never)
    })
    await waitFor(() => expect(h2.result.current.isSuccess).toBe(true))
    const h3 = renderHook(() => useDiagnoseRetrievalModel(), { wrapper })
    await act(async () => {
      h3.result.current.mutate({ model: 'm' } as never)
    })
    await waitFor(() => expect(h3.result.current.isSuccess).toBe(true))
    const h4 = renderHook(() => useListProviderModels(), { wrapper })
    await act(async () => {
      h4.result.current.mutate({ type: 'openai_chat_completions' } as never)
    })
    await waitFor(() => expect(h4.result.current.isSuccess).toBe(true))
    const h5 = renderHook(() => useClearRetrievalModel(), { wrapper })
    await act(async () => {
      h5.result.current.mutate()
    })
    await waitFor(() => expect(h5.result.current.isSuccess).toBe(true))
    expect(mClearRetrievalKey).toHaveBeenCalledOnce()
  })
})

// 薄封装：renderHook 一次只观察一个 hook，多个查询各自合成一个观察点
function usePoolsData() {
  return usePools()
}
function useRetrievalData() {
  return useRetrievalModel()
}
