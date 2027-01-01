import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import type { TrafficFilters } from '@/api/types'
import { isoToLocalInput } from '@/lib/datetime'
import { TrafficFilterBar } from './TrafficFilterBar'

const EMPTY: TrafficFilters = { method: '', contentType: '', statusClass: '', search: '', since: '', until: '' }

function renderBar(over: Partial<Parameters<typeof TrafficFilterBar>[0]> = {}) {
  const props = {
    filters: { ...EMPTY } as TrafficFilters,
    contentTypes: ['application/json', 'text/html'],
    onChange: vi.fn(),
    onReset: vi.fn(),
    onRefresh: vi.fn(),
    ...over,
  }
  render(<TrafficFilterBar {...props} />)
  return props
}

const optionLabels = (select: HTMLElement) =>
  Array.from(select.querySelectorAll('option')).map((o) => o.textContent)

describe('TrafficFilterBar 枚举筛选', () => {
  it('类型/方法/状态三个下拉列出固定选项，改动即上报合并后的筛选', async () => {
    const props = renderBar()
    const typeSelect = screen.getByRole('combobox', { name: '按 Content-Type 筛选' })
    expect(optionLabels(typeSelect)).toEqual(['全部类型', 'application/json', 'text/html'])

    const methodSelect = screen.getByRole('combobox', { name: '按方法筛选' })
    expect(optionLabels(methodSelect)).toEqual([
      '全部方法', 'GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'HEAD', 'OPTIONS',
    ])

    const statusSelect = screen.getByRole('combobox', { name: '按状态大类筛选' })
    expect(optionLabels(statusSelect)).toEqual(['全部状态', '2xx 成功', '3xx 跳转', '4xx 客户端', '5xx 服务端'])

    const user = userEvent.setup()
    await user.selectOptions(statusSelect, '4')
    expect(props.onChange).toHaveBeenCalledWith({ ...EMPTY, statusClass: '4' })
    expect((props.onChange as ReturnType<typeof vi.fn>).mock.calls[0][1]).toBeUndefined() // 下拉改动是导航，写历史
  })

  it('下拉选中值与筛选回显一致（URL 还原后选中项不跳回默认）', () => {
    renderBar({ filters: { ...EMPTY, method: 'POST', contentType: 'text/html', statusClass: '5' } })
    expect((screen.getByRole('combobox', { name: '按方法筛选' }) as HTMLSelectElement).value).toBe('POST')
    expect((screen.getByRole('combobox', { name: '按 Content-Type 筛选' }) as HTMLSelectElement).value).toBe('text/html')
    expect((screen.getByRole('combobox', { name: '按状态大类筛选' }) as HTMLSelectElement).value).toBe('5')
  })
})

// 搜索词的防抖要走定时器，用 fireEvent + 假定时器最省事
describe('TrafficFilterBar 搜索框', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())

  it('搜索词停顿后才以 replace 写回（打字不进历史）；清空立即上报', () => {
    const props = { filters: { ...EMPTY } as TrafficFilters, contentTypes: [], onChange: vi.fn(), onReset: vi.fn(), onRefresh: vi.fn() }
    const view = render(<TrafficFilterBar {...props} />)
    const input = screen.getByRole('textbox', { name: '搜索主机或 URL（支持 * 通配）' })

    fireEvent.change(input, { target: { value: 'api.example*' } })
    expect(props.onChange).not.toHaveBeenCalled()

    act(() => vi.advanceTimersByTime(300))
    expect(props.onChange).toHaveBeenCalledTimes(1)
    expect(props.onChange).toHaveBeenCalledWith({ ...EMPTY, search: 'api.example*' }, { replace: true })

    // 上层把词收下后再传回来，此时清空才是「生效中的词被清掉」
    view.rerender(<TrafficFilterBar {...props} filters={{ ...EMPTY, search: 'api.example*' }} />)
    fireEvent.change(input, { target: { value: '' } })
    expect(props.onChange).toHaveBeenLastCalledWith({ ...EMPTY }, { replace: true })
  })

  it('搜索还未提交时清空已有筛选，不再写回原草稿', () => {
    const props = renderBar({ filters: { ...EMPTY, method: 'GET' } })
    const input = screen.getByRole('textbox', { name: /搜索主机/ })
    fireEvent.change(input, { target: { value: 'draft' } })
    fireEvent.click(screen.getByRole('button', { name: '清空筛选' }))
    act(() => vi.advanceTimersByTime(300))
    expect(props.onReset).toHaveBeenCalledOnce()
    expect(props.onChange).not.toHaveBeenCalled()
    expect(input).toHaveValue('')
  })

  it('刷新钮按当前的词重取', () => {
    const props = renderBar()
    fireEvent.click(screen.getByRole('button', { name: '刷新' }))
    expect(props.onRefresh).toHaveBeenCalledTimes(1)
  })
})

describe('TrafficFilterBar 清空与时间范围', () => {
  it('有筛选在生效时才出现「清空筛选」，点击交给 onReset', async () => {
    const user = userEvent.setup()
    const props = renderBar({ filters: { ...EMPTY, search: 'x' } })
    await user.click(screen.getByRole('button', { name: /清空筛选/ }))
    expect(props.onReset).toHaveBeenCalledTimes(1)

    cleanup()
    renderBar()
    expect(screen.queryByRole('button', { name: /清空筛选/ })).not.toBeInTheDocument()
  })

  it('时间范围触发钮摘要当前区间', () => {
    renderBar()
    expect(screen.getByRole('button', { name: '捕获时间：全部时间' })).toBeTruthy()
    cleanup()
    const since = '2026-01-01T00:00:00Z'
    renderBar({ filters: { ...EMPTY, since } })
    // since 是 RFC3339，触发钮显示换算后的 datetime-local 摘要（MM-DD HH:mm），时区换算与 lib/datetime 同一结果
    const local = isoToLocalInput(since)
    expect(screen.getByRole('button', { name: `捕获时间：${local.slice(5, 10)} ${local.slice(11, 16)} → 现在` })).toBeTruthy()
  })
})
