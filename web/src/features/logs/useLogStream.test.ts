import { StrictMode, createElement, type ReactNode } from 'react'
import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { MAX_ENTRIES, useLogStream } from './useLogStream'
import { readLogs } from '@/api/logs'
import type { LogFilters, LogReadResponse } from '@/api/types'

vi.mock('@/api/logs', () => ({ readLogs: vi.fn() }))
const mockedRead = vi.mocked(readLogs)

const FILTERS: LogFilters = { process: '', instance: '', level: '', search: '' }
const page = () => ({ entries: [], cursors: { api: { file: 'f', offset: 1 } }, reset: [], truncated: [] })
const row = { file: 'api', service: 'api', offset: 0, level: 'info', time: '', message: '首条', instance: '' }

function deferRead() {
  let finish!: (response: LogReadResponse) => void
  mockedRead.mockReturnValueOnce(new Promise((resolve) => { finish = resolve }))
  return finish
}

describe('useLogStream 轮询', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => {
    vi.useRealTimers()
    vi.resetAllMocks()
  })

  it('暂停不再发请求，恢复立即接着原游标读取', async () => {
    mockedRead.mockResolvedValue(page())
    const { rerender } = renderHook((live) => useLogStream(FILTERS, live), { initialProps: true })
    await act(async () => vi.advanceTimersByTimeAsync(10))
    rerender(false)
    await act(async () => vi.advanceTimersByTimeAsync(6000))
    expect(mockedRead).toHaveBeenCalledTimes(1)
    await act(async () => rerender(true))
    expect(mockedRead).toHaveBeenCalledTimes(2)
    expect(mockedRead.mock.calls[1][1]).toEqual(page().cursors)
  })

  it('首读中暂停：等原请求给出快照，不轮询，恢复时从快照游标续读', async () => {
    const finish = deferRead()
    mockedRead.mockResolvedValue(page())
    const { result, rerender } = renderHook((live) => useLogStream(FILTERS, live), { initialProps: true })
    rerender(false)
    expect(result.current.loading).toBe(true)
    await act(async () => finish({ ...page(), entries: [row] }))
    expect(result.current.loading).toBe(false)
    expect(result.current.byFile.get('api')).toEqual([row])
    await act(async () => vi.advanceTimersByTimeAsync(6000))
    expect(mockedRead).toHaveBeenCalledTimes(1)
    await act(async () => rerender(true))
    expect(mockedRead).toHaveBeenCalledTimes(2)
    expect(mockedRead).toHaveBeenLastCalledWith(FILTERS, page().cursors, MAX_ENTRIES)
  })

  it('首读未落定就暂停再恢复：不并发重读，落定后才开始计时轮询', async () => {
    const finish = deferRead()
    mockedRead.mockResolvedValue(page())
    const { result, rerender } = renderHook((live) => useLogStream(FILTERS, live), { initialProps: true })
    rerender(false)
    rerender(true)
    await act(async () => vi.advanceTimersByTimeAsync(6000))
    expect(mockedRead).toHaveBeenCalledTimes(1)
    await act(async () => finish({ ...page(), entries: [row] }))
    expect(result.current.appended).toBe(1)
    await act(async () => vi.advanceTimersByTimeAsync(3000))
    expect(mockedRead).toHaveBeenCalledTimes(2)
    expect(mockedRead).toHaveBeenLastCalledWith(FILTERS, page().cursors, MAX_ENTRIES)
  })

  it('增量中暂停：迟到的增量不改变快照和游标', async () => {
    mockedRead.mockResolvedValueOnce({ ...page(), entries: [row] })
    const finish = deferRead()
    mockedRead.mockResolvedValue(page())
    const { result, rerender } = renderHook((live) => useLogStream(FILTERS, live), { initialProps: true })
    await act(async () => vi.advanceTimersByTimeAsync(3000))
    expect(mockedRead).toHaveBeenCalledTimes(2)
    rerender(false)
    await act(async () => finish({ ...page(), reset: ['api'], cursors: {} }))
    expect(result.current.byFile.get('api')).toEqual([row])
    expect(result.current.rotated.size).toBe(0)
    await act(async () => rerender(true))
    expect(mockedRead).toHaveBeenCalledTimes(3)
    expect(mockedRead).toHaveBeenLastCalledWith(FILTERS, page().cursors, MAX_ENTRIES)
  })

  it('暂停下切筛选和手动刷新各冷读一次，先前的首读迟到也不混入', async () => {
    const finishOld = deferRead()
    const finishFilter = deferRead()
    mockedRead.mockResolvedValue({ ...page(), entries: [row] })
    const { result, rerender } = renderHook(({ live, filters }) => useLogStream(filters, live), {
      initialProps: { live: true, filters: FILTERS },
    })
    rerender({ live: false, filters: FILTERS })
    rerender({ live: false, filters: { ...FILTERS, level: 'warn' } })
    await act(async () => finishOld({ ...page(), entries: [row] }))
    expect(result.current.loading).toBe(true)
    expect(result.current.byFile.size).toBe(0)
    await act(async () => result.current.refresh())
    await act(async () => finishFilter({ ...page(), reset: ['api'] }))
    await act(async () => vi.advanceTimersByTimeAsync(6000))
    expect(result.current.byFile.get('api')).toEqual([row])
    expect(mockedRead.mock.calls.map((call) => call[1])).toEqual([null, null, null])
  })

  it('空增量只推进游标，不重建日志桶；没有新行的轮转仍清空旧桶', async () => {
    const row = { file: 'api', service: 'api', offset: 0, level: 'info', time: '', message: '旧行', instance: '' }
    const cursors = { api: { file: 'f', offset: 8 } }
    mockedRead.mockResolvedValueOnce({ ...page(), entries: [row] })
      .mockResolvedValueOnce({ ...page(), cursors })
      .mockResolvedValueOnce({ ...page(), reset: ['api'] })
    const { result } = renderHook(() => useLogStream(FILTERS, true))
    await act(async () => vi.advanceTimersByTimeAsync(10))
    const buckets = result.current.byFile
    await act(async () => vi.advanceTimersByTimeAsync(3000))
    expect(result.current.byFile).toBe(buckets)
    await act(async () => vi.advanceTimersByTimeAsync(3000))
    expect(mockedRead.mock.calls[2][1]).toEqual(cursors)
    expect(result.current.byFile.size).toBe(0)
    expect(result.current.rotated.has('api')).toBe(true)
  })

  // 请求慢于轮询周期时不得并发：并发请求携带同一游标，返回后会重复追加日志。
  it('上一次请求未落定前不发起下一次', async () => {
    let finish!: (v: ReturnType<typeof page>) => void
    mockedRead.mockImplementationOnce(() => new Promise((r) => (finish = r)))
    mockedRead.mockResolvedValue(page() as never)
    renderHook(() => useLogStream(FILTERS, true))

    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000) // 远超轮询周期，首个请求仍在途
    })
    expect(mockedRead).toHaveBeenCalledTimes(1)

    await act(async () => {
      finish(page())
      await vi.advanceTimersByTimeAsync(3_000)
    })
    expect(mockedRead).toHaveBeenCalledTimes(2)
  })

  // 状态更新函数必须是纯函数：React（开发态 StrictMode、并发渲染重放）可能对同一 prev 调用
  // 两次。曾在更新函数里 push 进上一份 state 的数组，导致同一批日志被追加两次（key 重复告警）。
  it('StrictMode 下增量合并不重复追加', async () => {
    const entry = (offset: number) => ({ file: 'api', service: 'httpapi', offset, level: 'info', time: '', message: `m${offset}` })
    mockedRead.mockResolvedValueOnce({ entries: [entry(1), entry(2)], cursors: { api: { file: 'f', offset: 2 } }, reset: [], truncated: [] } as never)
    mockedRead.mockResolvedValueOnce({ entries: [entry(3)], cursors: { api: { file: 'f', offset: 3 } }, reset: [], truncated: [] } as never)
    mockedRead.mockResolvedValue(page() as never)
    const wrapper = ({ children }: { children: ReactNode }) => createElement(StrictMode, null, children)
    const { result } = renderHook(() => useLogStream(FILTERS, true), { wrapper })

    await act(async () => {
      await vi.advanceTimersByTimeAsync(3_500)
    })
    expect(result.current.byFile.get('api')?.map((e) => e.offset)).toEqual([1, 2, 3])
  })
})

describe('useLogStream 新增计数', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => {
    vi.useRealTimers()
    vi.resetAllMocks()
  })

  // 桶满之后每进一条就丢一条最旧的，条数不变：页面要靠追加量而不是条数差判断有没有新日志，
  // 否则满桶之后既不自动滚到底，也不提示「有新日志」。
  it('满桶后追加照样计入新增', async () => {
    const entry = (offset: number) => ({ file: 'api', service: 'httpapi', offset, level: 'info', time: '', message: `m${offset}` })
    const full = Array.from({ length: MAX_ENTRIES }, (_, i) => entry(i + 1))
    mockedRead.mockResolvedValueOnce({ entries: full, cursors: { api: { file: 'f', offset: MAX_ENTRIES } }, reset: [], truncated: [] } as never)
    mockedRead.mockResolvedValueOnce({ entries: [entry(MAX_ENTRIES + 1), entry(MAX_ENTRIES + 2)], cursors: { api: { file: 'f', offset: MAX_ENTRIES + 2 } }, reset: [], truncated: [] } as never)
    mockedRead.mockResolvedValue(page() as never)
    const { result } = renderHook(() => useLogStream(FILTERS, true))

    await act(async () => {
      await vi.advanceTimersByTimeAsync(100)
    })
    expect(result.current.appended).toBe(MAX_ENTRIES)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(3_000)
    })
    expect(result.current.byFile.get('api')).toHaveLength(MAX_ENTRIES)
    expect(result.current.appended).toBe(MAX_ENTRIES + 2)

    await act(async () => result.current.refresh())
    expect(result.current.appended).toBe(0)
  })
})

describe('useLogStream 日志轮转', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => {
    vi.useRealTimers()
    vi.resetAllMocks()
  })

  // 增量读到一半文件轮转了：后端置 reset、从新文件开头重取。该进程的旧累积整段换成新文件的内容
  // （偏移从头编，混在一起 key 会撞），并标出「已轮转」让页面提示；游标原样回传文件身份。
  it('reset 的进程换成新文件内容，并标为已轮转', async () => {
    const entry = (offset: number, message: string) => ({ file: 'serve', service: 'api', offset, level: 'info', time: '', message })
    mockedRead.mockResolvedValueOnce({
      entries: [entry(0, '旧一'), entry(50, '旧二')],
      cursors: { serve: { file: 'old', offset: 100 } },
      reset: [],
      truncated: [],
    } as never)
    mockedRead.mockResolvedValueOnce({
      entries: [entry(0, '新一'), entry(60, '新二')],
      cursors: { serve: { file: 'new', offset: 120 } },
      reset: ['serve'],
      truncated: [],
    } as never)
    mockedRead.mockResolvedValue({ entries: [], cursors: { serve: { file: 'new', offset: 120 } }, reset: [], truncated: [] } as never)
    const { result } = renderHook(() => useLogStream(FILTERS, true))

    await act(async () => {
      await vi.advanceTimersByTimeAsync(100)
    })
    expect(result.current.rotated.size).toBe(0)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(3_000)
    })
    expect(mockedRead.mock.calls[1][1]).toEqual({ serve: { file: 'old', offset: 100 } })
    expect(result.current.byFile.get('serve')?.map((e) => e.message)).toEqual(['新一', '新二'])
    expect([...result.current.rotated]).toEqual(['serve'])

    // 下一轮没有轮转：提示保留到用户刷新
    await act(async () => {
      await vi.advanceTimersByTimeAsync(3_000)
    })
    expect([...result.current.rotated]).toEqual(['serve'])
    await act(async () => result.current.refresh())
    expect(result.current.rotated.size).toBe(0)
  })
})
