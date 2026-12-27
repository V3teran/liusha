import type { ReactNode } from 'react'
import { act } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { useCredentialList, useDeleteCredentialIdentity, useSaveCredentialIdentity } from './useCredentialQueries'
import { deleteCredentialIdentity, listCredentials, saveCredentialIdentity } from '@/api/credentials'

vi.mock('@/api/credentials', () => ({
  listCredentials: vi.fn(),
  saveCredentialIdentity: vi.fn(async () => undefined),
  deleteCredentialIdentity: vi.fn(async () => undefined),
}))

const mockList = vi.mocked(listCredentials)
const mockSave = vi.mocked(saveCredentialIdentity)
const mockDelete = vi.mocked(deleteCredentialIdentity)

const ENTRY = { type: 'headers', key: 'Cookie', value: 'sid=1' }

function makeClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
}

const wrapperFor = (client: QueryClient) =>
  ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>

beforeEach(() => {
  // 各用例互不串计数与上一次的实现（mockResolvedValue 会留在 mock 上）
  mockList.mockReset()
  mockSave.mockClear()
  mockDelete.mockClear()
})

describe('useCredentialList 凭证列表', () => {
  it('列表行把 host 从身份里拆出来：行键是「主机/用户名」，身份是其余字段', async () => {
    mockList.mockResolvedValue({
      items: [{ host: 'a.local', username: 'root', role: 'admin', credentials: [ENTRY] }],
      total: 7,
    })
    const { result } = renderHook(() => useCredentialList('', 1, 50), { wrapper: wrapperFor(makeClient()) })
    await waitFor(() => expect(result.current.total).toBe(7))
    expect(result.current.rows).toEqual([
      { rowId: 'a.local/root', host: 'a.local', identity: { username: 'root', role: 'admin', credentials: [ENTRY] } },
    ])
  })

  it('页还没回来（或没有数据）时行是空的、总数为 0，表格不至于拿 undefined 渲染', () => {
    mockList.mockReturnValue(new Promise(() => {}))
    const { result } = renderHook(() => useCredentialList('', 1, 50), { wrapper: wrapperFor(makeClient()) })
    expect(result.current.rows).toEqual([])
    expect(result.current.total).toBe(0)
  })

  it('检索词、页码与每页条数原样交给服务端（检索、排序、分页都在服务端）', async () => {
    mockList.mockResolvedValue({ items: [], total: 0 })
    renderHook(() => useCredentialList('db', 2, 10), { wrapper: wrapperFor(makeClient()) })
    await waitFor(() => expect(mockList).toHaveBeenCalledWith('db', 2, 10))
  })
})

describe('凭证身份的变更', () => {
  it('录入身份：交给接口的是 host 与身份载荷，成功后凭证列表自动重取', async () => {
    mockList.mockResolvedValue({ items: [], total: 0 })
    const client = makeClient()
    const { result } = renderHook(
      () => ({ list: useCredentialList('', 1, 50), save: useSaveCredentialIdentity() }),
      { wrapper: wrapperFor(client) },
    )
    await waitFor(() => expect(result.current.list.query.isSuccess).toBe(true))
    expect(mockList).toHaveBeenCalledTimes(1)

    act(() => {
      result.current.save.mutate({ host: 'a.local', username: 'root', role: 'ops', credentials: [ENTRY] })
    })
    await waitFor(() =>
      expect(mockSave).toHaveBeenCalledWith('a.local', { username: 'root', role: 'ops', credentials: [ENTRY] }),
    )
    // 失效 ['credentials'] 令挂着的列表查询重取
    await waitFor(() => expect(mockList).toHaveBeenCalledTimes(2))
  })

  it('删除身份：host 与用户名交给接口，成功后凭证列表自动重取', async () => {
    mockList.mockResolvedValue({ items: [], total: 0 })
    const client = makeClient()
    const { result } = renderHook(
      () => ({ list: useCredentialList('', 1, 50), remove: useDeleteCredentialIdentity() }),
      { wrapper: wrapperFor(client) },
    )
    await waitFor(() => expect(result.current.list.query.isSuccess).toBe(true))
    expect(mockList).toHaveBeenCalledTimes(1)

    act(() => {
      result.current.remove.mutate({ host: 'a.local', username: 'root' })
    })
    await waitFor(() => expect(mockDelete).toHaveBeenCalledWith('a.local', 'root'))
    await waitFor(() => expect(mockList).toHaveBeenCalledTimes(2))
  })
})
