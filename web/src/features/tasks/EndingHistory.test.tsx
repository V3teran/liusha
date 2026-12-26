import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { getTaskEndings, type TaskEndingRecord } from '@/api/tasks'
import { EndingHistory } from './EndingHistory'

vi.mock('@/api/tasks', () => ({ getTaskEndings: vi.fn() }))

const latest: TaskEndingRecord = {
  task_id: 't1', ending_id: 'new', status: 'completed', ending: 'budget',
  ending_note: '第二次结束', ended_at: '2026-12-05T10:00:00Z',
  disputed: [], wrap_up_objection: null,
  outstanding: { leads: [], directions: [], hypotheses: [], actions: [] },
}

function show(endingId?: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><EndingHistory taskId="t1" endingId={endingId} /></QueryClientProvider>)
  expect(getTaskEndings).not.toHaveBeenCalled()
  fireEvent.click(screen.getByRole('button', { name: endingId ? '查看当次结束记录' : '历次结束记录' }))
}

describe('结束记录', () => {
  it('根据历史消息的结束编号显示当时明细，不取续接后的最新结算', async () => {
    vi.mocked(getTaskEndings).mockClear().mockResolvedValue([latest, {
      ...latest, ending_id: 'old', ending: 'converged', ending_note: '第一次结束', ended_at: '2026-12-01T10:00:00Z',
      disputed: [{ id: 'a', statement: '分类口径', reason: '已明确', objection: '定义有歧义' }],
      wrap_up_objection: '尚待讨论',
    }])
    show('old')
    expect(await screen.findByText('第一次结束')).toBeVisible()
    expect(screen.queryByText('第二次结束')).toBeNull()
    expect(screen.getByText('分类口径')).toBeVisible()
    expect(screen.getByText(/定义有歧义/)).toBeVisible()
    expect(screen.getByText(/尚待讨论/)).toBeVisible()
    expect(screen.getByText('无未结事项')).toBeVisible()
  })

  it('已知无异议与没有复核记录分开，不从旧说明中提取异议', async () => {
    vi.mocked(getTaskEndings).mockClear().mockResolvedValue([
      { ...latest, ending: 'converged', wrap_up_objection: '' },
      { ...latest, ending_id: 'old', ending: 'converged', ending_note: '原说明（监察者不同意收尾：原话）', wrap_up_objection: null },
    ])
    show()
    expect(await screen.findByText('收尾无保留异议')).toBeVisible()
    expect(screen.getByText('收尾意见未记录')).toBeVisible()
    expect(screen.getByText('原说明（监察者不同意收尾：原话）')).toBeVisible()
    expect(screen.queryByText('监察者不同意收尾：原话')).toBeNull()
  })

  it('找不到对应结束记录时不展示最近一条', async () => {
    vi.mocked(getTaskEndings).mockClear().mockResolvedValue([latest])
    show('missing')
    expect(await screen.findByText('未找到当次结束记录')).toBeVisible()
    expect(screen.queryByText('第二次结束')).toBeNull()
  })

  it('未采集的事项不是零，非收敛结局不推断是否认可收尾', async () => {
    vi.mocked(getTaskEndings).mockClear().mockResolvedValue([{ ...latest, outstanding: null, disputed: null }])
    show()
    expect(await screen.findByText('未结事项未记录')).toBeVisible()
    expect(screen.getByText('关闭异议未记录')).toBeVisible()
    expect(screen.getByText('收尾复核：不适用')).toBeVisible()
    expect(screen.queryByText('无未结事项')).toBeNull()
  })
})
