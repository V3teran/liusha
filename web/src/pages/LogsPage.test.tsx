import { beforeAll, describe, expect, it, vi, beforeEach } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { LogsPage } from '@/pages/LogsPage'
import { listLogProcesses, readLogs } from '@/api/logs'
import type { LogEntry, LogFilters, LogProcessInfo, LogReadResponse } from '@/api/types'

vi.mock('@/api/logs', () => ({
  listLogProcesses: vi.fn(),
  readLogs: vi.fn(),
}))

const mockedListLogProcesses = listLogProcesses as unknown as ReturnType<typeof vi.fn>
const mockedReadLogs = readLogs as unknown as ReturnType<typeof vi.fn>

function makeEntry(overrides: Partial<LogEntry> = {}): LogEntry {
  return {
    offset: 100,
    file: 'api',
    time: '2026-01-01T10:00:01.500Z',
    level: 'info',
    service: 'httpapi',
    instance: '72661@hohehoe.local',
    caller: 'httpapi/a.go:1',
    message: 'GET /api/tasks 200',
    ...overrides,
  }
}

// makeProcess 造一份日志文件的概况：单份时文件名即组件名，component 跟着 name 走。
function makeProcess(overrides: Partial<LogProcessInfo> = {}): LogProcessInfo {
  return {
    name: 'api',
    component: overrides.name ?? 'api',
    size_bytes: 4096,
    mod_time: '2026-01-01T10:00:02Z',
    instances: ['72661@hohehoe.local'],
    ...overrides,
  }
}

function makeResponse(entries: LogEntry[]): LogReadResponse {
  return { entries, cursors: { api: { file: '1000004-2a', offset: 4096 } }, reset: [], truncated: [] }
}

// React Query 需要 Provider；筛选态走 URL 需要 Router（对齐 FindingsPage 测试模式）。
function renderPage(url = '/logs') {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter initialEntries={[url]}>
        <LogsPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('LogsPage', () => {
  beforeAll(() => {
    // jsdom 未实现 Element.scrollTo（跟随滚底的 effect 会用到）
    Element.prototype.scrollTo = () => {}
  })

  beforeEach(() => {
    mockedListLogProcesses.mockReset()
    mockedReadLogs.mockReset()
    mockedListLogProcesses.mockResolvedValue({
      processes: [makeProcess(), makeProcess({ name: 'proxy' })],
    })
  })

  // 续读时文件已轮转：旧日志被换成新文件开头起的内容，计数旁提示哪个进程轮转了，不悄悄换掉
  it('增量续读遇到日志轮转：提示已从新文件开头重读', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      mockedReadLogs.mockResolvedValueOnce(makeResponse([makeEntry({ message: '轮转前' })]))
      mockedReadLogs.mockResolvedValueOnce({
        ...makeResponse([makeEntry({ offset: 0, message: '新文件第一条' })]),
        reset: ['api'],
      })
      mockedReadLogs.mockResolvedValue(makeResponse([]))
      renderPage()
      expect(await screen.findByText('轮转前')).toBeTruthy()
      expect(screen.queryByText(/日志已轮转/)).toBeNull()

      await act(async () => { await vi.advanceTimersByTimeAsync(3_000) })
      expect(await screen.findByText('新文件第一条')).toBeTruthy()
      expect(screen.queryByText('轮转前')).toBeNull()
      expect(screen.getByText(/api 日志已轮转，已从新文件开头重读/)).toBeTruthy()
    } finally {
      vi.useRealTimers()
    }
  })

  it('首屏返回前点暂停仍显示加载中，随后显示这次读到的日志', async () => {
    let finish!: (response: LogReadResponse) => void
    mockedReadLogs.mockReturnValueOnce(new Promise<LogReadResponse>((resolve) => { finish = resolve }))
    renderPage()
    fireEvent.click(screen.getByRole('button', { name: '实时跟随中' }))
    expect(screen.getByText('加载中… · 已暂停')).toBeTruthy()
    expect(screen.queryByText('暂无日志')).toBeNull()
    await act(async () => finish(makeResponse([makeEntry({ message: '暂停时的首屏' })])))
    expect(screen.getByText('暂停时的首屏')).toBeTruthy()
    expect(screen.getByText('共 1 条 · 已暂停')).toBeTruthy()
    expect(mockedReadLogs).toHaveBeenCalledTimes(1)
  })

  it('冷读渲染日志行（时间/级别/进程·实例/消息/caller）', async () => {
    mockedReadLogs.mockResolvedValue(makeResponse([makeEntry()]))
    renderPage()
    expect(await screen.findByText('GET /api/tasks 200')).toBeTruthy()
    expect(screen.getByTitle('72661@hohehoe.local')).toBeTruthy()
    expect(screen.getByText('httpapi/a.go:1')).toBeTruthy()
    expect(screen.getByText(/共 1 条/)).toBeTruthy()
  })

  it('error 行：摘要合成「message: error」，展开显示 error 值与业务字段', async () => {
    const user = userEvent.setup()
    mockedReadLogs.mockResolvedValue(
      makeResponse([
        makeEntry({
          level: 'error',
          message: 'list conversations failed',
          error: 'connect refused',
          fields: { task_id: 't-1' },
        }),
      ]),
    )
    renderPage()
    // 行内摘要 = message 前缀 + 错误文本，不再是光秃秃的 message
    const row = await screen.findByText('list conversations failed: connect refused')
    await user.click(row)
    expect(await screen.findByText('error: connect refused')).toBeTruthy()
    expect(screen.getByText('task_id: t-1')).toBeTruthy()
    // 实例与调用位置在窄屏行内隐藏，展开详情必须带上
    expect(screen.getByText('instance: 72661@hohehoe.local')).toBeTruthy()
    expect(screen.getByText('caller: httpapi/a.go:1')).toBeTruthy()
    // 再点收起
    await user.click(row)
    await waitFor(() => expect(screen.queryByText('error: connect refused')).toBeNull())
  })

  it('访问日志形状合成「方法 路径 状态 · 耗时 · 客户端」摘要', async () => {
    mockedReadLogs.mockResolvedValue(
      makeResponse([
        makeEntry({
          message: 'request',
          fields: { method: 'GET', path: '/api/logs', status: 200, latency_ms: 0, client: '::1' },
        }),
      ]),
    )
    renderPage()
    // "request" 占位符还原为可读的访问摘要
    expect(await screen.findByText('GET /api/logs 200 · 0ms · ::1')).toBeTruthy()
  })

  it('无错误字段时业务字段以 k=v 拼接为摘要', async () => {
    mockedReadLogs.mockResolvedValue(
      makeResponse([makeEntry({ message: 'action completed', fields: { task_id: 't-1', action_id: 'a-9' } })]),
    )
    renderPage()
    expect(await screen.findByText('task_id=t-1 action_id=a-9')).toBeTruthy()
  })

  it('组件筛选变化触发带 process 参数的重取', async () => {
    const user = userEvent.setup()
    mockedReadLogs.mockResolvedValue(makeResponse([makeEntry()]))
    renderPage()
    await waitFor(() => expect(mockedReadLogs).toHaveBeenCalled())
    await user.selectOptions(screen.getByLabelText('按组件筛选'), 'proxy')
    await waitFor(() => {
      const filters = mockedReadLogs.mock.calls.at(-1)![0] as LogFilters
      expect(filters.process).toBe('proxy')
      expect(filters.instance).toBe('') // 切组件时实例联动清空
    })
  })

  it.each(['/logs', '/logs?level=warn'])('清空筛选连同尚未提交的搜索词一起清掉：%s', async (url) => {
    vi.useFakeTimers()
    try {
      mockedReadLogs.mockResolvedValue(makeResponse([]))
      renderPage(url)
      const input = screen.getByLabelText('搜索日志')
      fireEvent.change(input, { target: { value: '未提交' } })
      fireEvent.click(screen.getByRole('button', { name: '清空筛选' }))
      expect(input).toHaveValue('')
      await act(async () => { await vi.advanceTimersByTimeAsync(500) })
      expect(screen.queryByText('清空筛选')).toBeNull()
      expect(mockedReadLogs.mock.calls.every(([filters]) => filters.search === '')).toBe(true)
      expect(mockedReadLogs.mock.calls.at(-1)![0].level).toBe('')
    } finally {
      vi.useRealTimers()
    }
  })

  it('级别筛选传 level 参数', async () => {
    const user = userEvent.setup()
    mockedReadLogs.mockResolvedValue(makeResponse([makeEntry()]))
    renderPage()
    await waitFor(() => expect(mockedReadLogs).toHaveBeenCalled())
    await user.selectOptions(screen.getByLabelText('按级别筛选'), 'error')
    await waitFor(() => {
      expect((mockedReadLogs.mock.calls.at(-1)![0] as LogFilters).level).toBe('error')
    })
  })

  it('组件选项只列有日志文件的组件，同一组件的多份日志只列一次', async () => {
    mockedListLogProcesses.mockResolvedValue({
      processes: [makeProcess(), makeProcess({ name: 'api-2', component: 'api' }), makeProcess({ name: 'proxy' })],
    })
    mockedReadLogs.mockResolvedValue(makeResponse([makeEntry()]))
    renderPage()
    const select = screen.getByLabelText('按组件筛选')
    await waitFor(() =>
      expect(Array.from(select.querySelectorAll('option')).map((o) => o.textContent)).toEqual(['全部组件', 'api', 'proxy']),
    )
  })

  // 旧链接带着已无日志文件的组件：选择框如实显示当前筛选，而不是假装「全部组件」
  it('URL 中的组件已无日志文件时仍显示为当前筛选', async () => {
    mockedReadLogs.mockResolvedValue(makeResponse([]))
    renderPage('/logs?process=serve')
    const select = screen.getByLabelText('按组件筛选') as HTMLSelectElement
    await waitFor(() => expect(select.value).toBe('serve'))
    expect(await screen.findByText('没有匹配的日志')).toBeTruthy()
  })

  it('没有任何日志文件：提示检查文件日志配置', async () => {
    mockedListLogProcesses.mockResolvedValue({ processes: [] })
    mockedReadLogs.mockResolvedValue(makeResponse([]))
    renderPage()
    expect(await screen.findByText('暂无日志')).toBeTruthy()
    expect(screen.getByText(/log\.to_file/)).toBeTruthy()
  })
})
