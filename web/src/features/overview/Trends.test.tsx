import type { ReactElement } from 'react'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import type { OverviewSnapshot } from '@/api/overview'
import { FindingsTrend, UsageTrend } from './Trends'

type Daily = OverviewSnapshot['findings']['daily']
type UsageDaily = OverviewSnapshot['usage']['daily']

const FINDINGS_DAILY: Daily = [
  { date: '2026-06-01', counts: { high: 2, low: 1 } },
  { date: '2026-06-02', counts: {} },
]

const USAGE_DAILY: UsageDaily = [
  { date: '2026-06-01', calls: 12, errors: 2, in_tokens: 1500, out_tokens: 500, cached_tokens: 0 },
  { date: '2026-06-02', calls: 5, errors: 0, in_tokens: 200, out_tokens: 800, cached_tokens: 0 },
]

const renderTrend = (ui: ReactElement) => render(<MemoryRouter>{ui}</MemoryRouter>)

describe('FindingsTrend 新增发现趋势', () => {
  it('标题带时间窗，量是窗内新增总数，档位与去处齐备', () => {
    const onDaysChange = vi.fn()
    renderTrend(<FindingsTrend daily={FINDINGS_DAILY} days={7} onDaysChange={onDaysChange} />)
    const panel = screen.getByRole('region', { name: '近 7 天新增发现' })
    expect(panel.textContent).toContain('3 条')
    expect(screen.getByRole('button', { name: '7 天' }).getAttribute('aria-pressed')).toBe('true')
    expect(screen.getByRole('link', { name: '发现台账' })).toHaveAttribute('href', '/findings')
  })

  it('点档位换时间窗', async () => {
    const user = userEvent.setup()
    const onDaysChange = vi.fn()
    renderTrend(<FindingsTrend daily={FINDINGS_DAILY} days={7} onDaysChange={onDaysChange} />)
    await user.click(screen.getByRole('button', { name: '30 天' }))
    expect(onDaysChange).toHaveBeenCalledWith(30)
  })

  it('每天的明细进图的可访问名：总数在前、各级别在后，零值级别不列', () => {
    renderTrend(<FindingsTrend daily={FINDINGS_DAILY} days={7} onDaysChange={vi.fn()} />)
    expect(screen.getByRole('img', { name: '6/1：3 条，高危 2、低危 1' })).toBeInTheDocument()
    expect(screen.getByRole('img', { name: '6/2（今天）：0 条' })).toBeInTheDocument()
  })

  it('附一份只给读屏的数据表', () => {
    renderTrend(<FindingsTrend daily={FINDINGS_DAILY} days={7} onDaysChange={vi.fn()} />)
    const table = screen.getByRole('table', { name: '每天新增的发现' })
    expect(table.textContent).toContain('2026-06-01')
    expect(table.textContent).toContain('3 条，高危 2、低危 1')
  })
})

describe('UsageTrend 模型消耗趋势', () => {
  it('标题带时间窗，量是窗内 Token 总数（紧凑写法），去处是模型调用页', () => {
    renderTrend(<UsageTrend usage={{ daily: USAGE_DAILY }} days={14} onDaysChange={vi.fn()} />)
    const panel = screen.getByRole('region', { name: '近 14 天模型消耗' })
    expect(panel.textContent).toContain('3.0k Token')
    expect(screen.getByRole('link', { name: '模型调用' })).toHaveAttribute('href', '/model-calls')
  })

  it('每天的明细是 Token 的输入输出拆分与调用次数，有错误的当天带错误数', () => {
    renderTrend(<UsageTrend usage={{ daily: USAGE_DAILY }} days={14} onDaysChange={vi.fn()} />)
    expect(screen.getByRole('img', { name: '6/1：2.0k Token（输入 1.5k · 输出 500），调用 12 次 · 错误 2' })).toBeInTheDocument()
    expect(screen.getByRole('img', { name: '6/2（今天）：1.0k Token（输入 200 · 输出 800），调用 5 次' })).toBeInTheDocument()
  })
})
