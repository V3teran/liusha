import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { RangePills } from './RangePills'

describe('RangePills 时间窗切换', () => {
  it('三档排成一组，当前档位按下、其余不按', () => {
    render(<RangePills value={14} onChange={vi.fn()} />)
    expect(screen.getByRole('group', { name: '统计时间窗' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '7 天' }).getAttribute('aria-pressed')).toBe('false')
    expect(screen.getByRole('button', { name: '14 天' }).getAttribute('aria-pressed')).toBe('true')
    expect(screen.getByRole('button', { name: '30 天' }).getAttribute('aria-pressed')).toBe('false')
  })

  it('点哪一档就把哪一档的天数交出去', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(<RangePills value={7} onChange={onChange} />)
    await user.click(screen.getByRole('button', { name: '30 天' }))
    expect(onChange).toHaveBeenCalledTimes(1)
    expect(onChange).toHaveBeenCalledWith(30)
  })
})
