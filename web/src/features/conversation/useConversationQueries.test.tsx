import { renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getConversation } from '@/api/conversations'
import type { Conversation } from '@/api/types'
import { useConversation } from './useConversationQueries'

vi.mock('@/api/conversations', () => ({ getConversation: vi.fn() }))

const conv = (id: string): Conversation =>
  ({ id, title: '对话', task_id: null }) as unknown as Conversation

function wrapper(children: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>
}

describe('useConversation 单个对话', () => {
  beforeEach(() => {
    vi.mocked(getConversation).mockReset()
  })

  it('id 为空不发请求', async () => {
    const { result } = renderHook(() => useConversation(''), { wrapper: (p) => wrapper(p.children) })
    await waitFor(() => expect(result.current.fetchStatus).toBe('idle'))
    expect(vi.mocked(getConversation)).not.toHaveBeenCalled()
  })

  it('id 有值取回对话', async () => {
    vi.mocked(getConversation).mockResolvedValue(conv('c1'))
    const { result } = renderHook(() => useConversation('c1'), { wrapper: (p) => wrapper(p.children) })
    await waitFor(() => expect(result.current.isSuccess).toBe(true))
    expect(result.current.data?.title).toBe('对话')
    expect(vi.mocked(getConversation)).toHaveBeenCalledWith('c1')
  })
})
