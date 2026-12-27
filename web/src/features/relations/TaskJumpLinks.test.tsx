import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { TaskSummary } from '@/api/types'
import { useTaskDetail } from '@/features/tasks/useTaskQueries'
import { TaskJumpLinks } from './TaskJumpLinks'

// 任务摘要与列表页共用缓存：打桩成可注入的假取值。
vi.mock('@/features/tasks/useTaskQueries', () => ({
  useTaskDetail: vi.fn(() => ({ data: undefined })),
}))

const mockDetail = useTaskDetail as unknown as ReturnType<typeof vi.fn>

function task(over: Partial<TaskSummary> = {}): TaskSummary {
  return {
    id: 't1',
    goal: '扫描目标',
    conversation_id: 'c1',
    source: 'manual',
    finding_count: 2,
    ...over,
  } as TaskSummary
}

function renderLinks(props: Partial<Parameters<typeof TaskJumpLinks>[0]> = {}) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <MemoryRouter>
        <TaskJumpLinks taskId="t1" targets={['task', 'conversation', 'findings', 'exploration', 'modelCall']} {...props} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  mockDetail.mockReturnValue({ data: undefined })
})

describe('TaskJumpLinks', () => {
  it('任务摘要还没取到时不渲染', () => {
    const { container } = renderLinks()
    expect(container).toBeEmptyDOMElement()
  })

  it('摘要取到后按任务限定落点：任务、对话、发现、探索图、模型调用', async () => {
    mockDetail.mockReturnValue({ data: task() })
    renderLinks()
    expect(await screen.findByRole('link', { name: '任务' })).toHaveAttribute('href', '/tasks?task=t1&selected=t1')
    expect(screen.getByRole('link', { name: '工作群' })).toHaveAttribute('href', '/conversations/direct?conversation=c1')
    // 有发现才放「发现」
    expect(screen.getByRole('link', { name: '发现' })).toHaveAttribute('href', '/findings?task=t1')
    expect(screen.getByRole('link', { name: '探索图' })).toHaveAttribute('href', '/exploration-graph?task=t1')
    expect(screen.getByRole('link', { name: '模型调用' })).toHaveAttribute('href', '/model-calls?task=t1')
  })

  it('没有对话、没有发现时对应的目标不放（不做通向空页面的按钮）', async () => {
    mockDetail.mockReturnValue({ data: task({ conversation_id: '', finding_count: 0 }) })
    renderLinks()
    await screen.findByRole('link', { name: '任务' })
    expect(screen.queryByRole('link', { name: '工作群' })).toBeNull()
    expect(screen.queryByRole('link', { name: '发现' })).toBeNull()
  })

  it('targets 只要其中几个：只渲染点名的目标', async () => {
    mockDetail.mockReturnValue({ data: task() })
    renderLinks({ targets: ['exploration'] })
    await screen.findByRole('link', { name: '探索图' })
    expect(screen.queryByRole('link', { name: '任务' })).toBeNull()
  })

  it('点击回调 onNavigate（抽屉用它收起自己）', async () => {
    const user = userEvent.setup()
    const onNavigate = vi.fn()
    mockDetail.mockReturnValue({ data: task() })
    renderLinks({ targets: ['task'], onNavigate })
    await user.click(await screen.findByRole('link', { name: '任务' }))
    await waitFor(() => expect(onNavigate).toHaveBeenCalledTimes(1))
  })

  it('没有目标成立时一个按钮都不渲染', () => {
    mockDetail.mockReturnValue({ data: task({ conversation_id: '', finding_count: 0 }) })
    const { container } = renderLinks({ targets: ['conversation', 'findings'] })
    expect(container).toBeEmptyDOMElement()
  })
})
