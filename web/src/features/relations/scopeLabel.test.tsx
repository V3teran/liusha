import { renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { describe, expect, it, vi } from 'vitest'
import { useScopeLabel } from './useScopeLabel'

// 依赖两个 query hook（任务详情与会话）：各自打桩成可注入的假取值。
vi.mock('@/features/tasks/useTaskQueries', () => ({
  useTaskDetail: vi.fn((id: string | null) => taskDetailFor(id)),
}))
vi.mock('@/features/conversation/useConversationQueries', () => ({
  useConversation: vi.fn((id: string) => convFor(id)),
}))

const taskDetailFor = vi.fn((id: string | null) => ({
  data: id ? { goal: '扫描\n  目标' } : undefined,
  isError: false,
}))
const convFor = vi.fn((id: string) => ({
  data: { title: '对话标题', id },
  isError: false,
}))

const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
const wrapper = ({ children }: { children: React.ReactNode }) => (
  <QueryClientProvider client={qc}>{children}</QueryClientProvider>
)

describe('useScopeLabel 范围显示名', () => {
  it('任务范围显示「任务：目标」，换行与空白折成一个空格', async () => {
    const { result } = renderHook(() => useScopeLabel({ kind: 'task', id: 't1' }), { wrapper })
    await waitFor(() => expect(result.current).toBe('任务：扫描 目标'))
  })

  it('会话范围显示「会话：标题」', async () => {
    taskDetailFor.mockReturnValue({ data: undefined, isError: false })
    const { result } = renderHook(() => useScopeLabel({ kind: 'conversation', id: 'c1' }), { wrapper })
    await waitFor(() => expect(result.current).toBe('会话：对话标题'))
  })

  it('scope 为 null 时返回 undefined（调用方显示占位）', () => {
    const { result } = renderHook(() => useScopeLabel(null), { wrapper })
    expect(result.current).toBeUndefined()
  })

  it('读取失败如实说「读取失败」', async () => {
    taskDetailFor.mockReturnValue({ data: undefined, isError: true })
    const { result } = renderHook(() => useScopeLabel({ kind: 'task', id: 't1' }), { wrapper })
    await waitFor(() => expect(result.current).toBe('任务：读取失败'))
  })
})
