import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Settlement } from '@/api/explorationgraph'

vi.mock('./useTaskQueries', async (importOriginal) => ({
  ...(await importOriginal<typeof import('./useTaskQueries')>()),
  useTaskSettlement: vi.fn(),
}))
vi.mock('./EndingHistory', () => ({ EndingHistory: () => <div data-testid="ending-history">历史结束记录</div> }))

import { TaskSettlement } from './TaskSettlement'
import { useTaskSettlement } from './useTaskQueries'

const settlement = (over: Partial<Settlement> = {}): Settlement =>
  ({
    closed_leads: null, closed_directions: null, disputed: null, outstanding: null,
    ...over,
  }) as Settlement

describe('TaskSettlement 任务的结算面板', () => {
  beforeEach(() => {
    vi.mocked(useTaskSettlement).mockReset()
  })

  it('读不到时显示加载中', () => {
    vi.mocked(useTaskSettlement).mockReturnValue({ data: undefined, error: null, refetch: vi.fn() } as never)
    render(<TaskSettlement taskId="t1" live={false} />)
    expect(screen.queryByText(/已关闭的/)).not.toBeInTheDocument()
    expect(screen.getByTestId('ending-history')).toBeInTheDocument()
  })

  it('读取失败给出错误态与重试', async () => {
    const user = userEvent.setup()
    const refetch = vi.fn()
    vi.mocked(useTaskSettlement).mockReturnValue({ data: undefined, error: new Error('超时'), refetch } as never)
    render(<TaskSettlement taskId="t1" live={false} />)
    expect(screen.getByText('结算读取失败')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /重试/ }))
    expect(refetch).toHaveBeenCalledOnce()
  })

  it('已关闭的方向与线索按次数从多到少列出', () => {
    vi.mocked(useTaskSettlement).mockReturnValue({
      data: settlement({ closed_leads: { exhausted: 2, moot: 3 }, closed_directions: { reached: 1 } }),
      error: null, refetch: vi.fn(),
    } as never)
    render(<TaskSettlement taskId="t1" live={false} />)
    // moot(3) 在 exhausted(2) 前
    expect(screen.getByText('已关闭的线索：已无必要 3 · 已走到头 2')).toBeInTheDocument()
    expect(screen.getByText('已关闭的方向：达成 1')).toBeInTheDocument()
  })

  it('计数为空的类别不渲染那一行；未结与异议交给 SettlementDetails', () => {
    vi.mocked(useTaskSettlement).mockReturnValue({
      data: settlement({ closed_leads: { concluded: 1 }, disputed: [], outstanding: { leads: [], directions: [], hypotheses: [], actions: [] } }),
      error: null, refetch: vi.fn(),
    } as never)
    const { container } = render(<TaskSettlement taskId="t1" live={false} />)
    expect(container.textContent).toContain('已关闭的线索：已有结论 1')
    expect(container.textContent).not.toContain('已关闭的方向')
    expect(container.textContent).toContain('无未结事项')
  })
})
