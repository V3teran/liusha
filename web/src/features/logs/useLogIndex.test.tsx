import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { listLogProcesses } from '@/api/logs'
import type { LogProcessInfo } from '@/api/types'
import { useLogIndex } from './useLogIndex'

vi.mock('@/api/logs', () => ({ listLogProcesses: vi.fn() }))
const mocked = vi.mocked(listLogProcesses)

// 同一组件多副本时一个组件有几份日志文件（runner、runner-2）；serve 部署全部组件在一个进程里。
const PROCESSES: LogProcessInfo[] = [
  { name: 'runner', component: 'runner', size_bytes: 1, mod_time: '', instances: ['111@host-a'] },
  { name: 'runner-2', component: 'runner', size_bytes: 1, mod_time: '', instances: ['222@host-b'] },
  { name: 'serve', component: 'serve', size_bytes: 1, mod_time: '', instances: ['333@host-a'] },
]

beforeEach(() => {
  vi.clearAllMocks()
  mocked.mockResolvedValue({ processes: PROCESSES })
})

function mount() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>
  return renderHook(() => useLogIndex(), { wrapper })
}

describe('useLogIndex 日志的去处', () => {
  it('组件单独跑时进程筛选就是它自己（它有日志文件）', async () => {
    const { result } = mount()
    await waitFor(() => expect(result.current.componentLog('runner')).toBe('runner'))
  })

  it('serve 部署里没有的组件落到 serve 的日志（同一种部署只有一种布局）', async () => {
    const { result } = mount()
    await waitFor(() => expect(result.current.componentLog('api')).toBe('serve'))
    expect(result.current.componentLog('sandbox')).toBe('serve')
  })

  it('名单里没有、也没有 serve 兜底时如实给空（链到日志页不带筛选）', async () => {
    mocked.mockResolvedValue({ processes: [{ name: 'api', component: 'api', size_bytes: 1, mod_time: '', instances: [] }] })
    const { result } = mount()
    await waitFor(() => expect(result.current.componentLog('api')).toBe('api'))
    expect(result.current.componentLog('runner')).toBeUndefined()
  })

  it('实例按文件找到去处：pid@host 写在哪份日志里', async () => {
    const { result } = mount()
    await waitFor(() => expect(result.current.fileOf('222@host-b')).toBe('runner-2'))
    expect(result.current.fileOf('999@nowhere')).toBeUndefined()
  })

  it('日志文件反查所属组件（run 记下的执行进程找它的组件）', async () => {
    const { result } = mount()
    await waitFor(() => expect(result.current.componentOfFile('serve')).toBe('serve'))
    expect(result.current.componentOfFile('runner-2')).toBe('runner')
    expect(result.current.componentOfFile('no-such-file')).toBeUndefined()
  })

  it('概况还没取到时三个查询都给空，不抛错', () => {
    mocked.mockReturnValue(new Promise(() => {})) // 一直挂起
    const { result } = mount()
    expect(result.current.componentLog('runner')).toBeUndefined()
    expect(result.current.fileOf('111@host-a')).toBeUndefined()
    expect(result.current.componentOfFile('runner')).toBeUndefined()
  })
})
