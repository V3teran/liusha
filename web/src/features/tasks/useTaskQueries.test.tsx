import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getTaskDetail, getTaskRun, getTaskUsage, listTasks } from '@/api/tasks'
import { useTaskDetail, useTaskList, useTaskRun, useTaskUsage } from './useTaskQueries'

vi.mock('@/api/tasks', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/api/tasks')>()),
  listTasks: vi.fn(),
  getTaskDetail: vi.fn(),
  getTaskUsage: vi.fn(),
  getTaskRun: vi.fn(),
}))

const wrapper = (children: ReactNode) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}
const renderQ = <T,>(hook: () => T) => renderHook(hook, { wrapper: (p) => wrapper(p.children) })

describe('useTaskQueries 任务的取数条件', () => {
  beforeEach(() => {
    vi.mocked(listTasks).mockReset()
    vi.mocked(getTaskDetail).mockReset()
    vi.mocked(getTaskUsage).mockReset()
    vi.mocked(getTaskRun).mockReset()
  })

  it('列表：筛选、页码、页大小原样交给接口', async () => {
    vi.mocked(listTasks).mockResolvedValue({ items: [], total: 0 } as never)
    const filters = { task: '', conversation: '', source: 'proxy', status: 'active', search: '注入', since: '', until: '' }
    const { result } = renderQ(() => useTaskList(filters as never, 2, 50))
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(vi.mocked(listTasks)).toHaveBeenCalledWith(2, 50, filters)
  })

  it('详情：未选中（id 为 null）不发请求', async () => {
    const { result } = renderQ(() => useTaskDetail(null))
    await waitFor(() => expect(result.current.fetchStatus).toBe('idle'))
    expect(vi.mocked(getTaskDetail)).not.toHaveBeenCalled()
  })

  it('详情：选中后取详情', async () => {
    vi.mocked(getTaskDetail).mockResolvedValue({ id: 't1', goal: '目标' } as never)
    const { result } = renderQ(() => useTaskDetail('t1'))
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(vi.mocked(getTaskDetail)).toHaveBeenCalledWith('t1')
  })

  it('用量：未选中不发请求；结束后也取一次静态用量（live 只决定要不要轮询）', async () => {
    const { result } = renderQ(() => useTaskUsage(null, false))
    await waitFor(() => expect(result.current.fetchStatus).toBe('idle'))
    expect(vi.mocked(getTaskUsage)).not.toHaveBeenCalled()

    vi.mocked(getTaskUsage).mockResolvedValue({ tokens_in: 1 } as never)
    const ended = renderQ(() => useTaskUsage('t1', false))
    await waitFor(() => expect(ended.result.current.isSuccess).toBe(true))
    expect(vi.mocked(getTaskUsage)).toHaveBeenCalledWith('t1')
  })

  it('存活 run 只在任务进行中查（谁在跑它是进行时的问题）', async () => {
    const { result } = renderQ(() => useTaskRun('t1', false))
    await waitFor(() => expect(result.current.fetchStatus).toBe('idle'))
    expect(vi.mocked(getTaskRun)).not.toHaveBeenCalled()
  })
})
