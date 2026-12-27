import { render, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import type { OverviewHealth } from '@/api/overview'
import type { LogIndex } from '@/features/logs/useLogIndex'
import { HealthStrip } from './HealthStrip'

function health(over: Partial<OverviewHealth> = {}): OverviewHealth {
  return {
    runner: {
      state: 'ok',
      instances: [{ host: 'a', pid: 42, started_at: '2026-06-01T00:00:00Z', concurrency: 3, active: 1, status: 'active' }],
    },
    proxy: { state: 'ok', last_seen_at: '2026-06-10T08:00:00Z', last_request_at: '2026-06-10T07:30:00Z', requests_last_hour: 12 },
    sandbox: { state: 'ok', reachable: 2, total: 2, down: [], tools_installed: 5, tools_total: 5, browser: true },
    postgres: { state: 'ok', version: '17.2', latency_ms: 2, connections: 8, max_connections: 100 },
    redis: { state: 'ok', version: '7.2', latency_ms: 1, used_memory_bytes: 2048, max_memory_bytes: 0 },
    ...over,
  }
}

function logsIndex(over: Partial<LogIndex> = {}): LogIndex {
  return {
    componentLog: (c) => (['runner', 'proxy', 'sandbox'].includes(c) ? c : undefined),
    fileOf: () => undefined,
    componentOfFile: () => undefined,
    ...over,
  }
}

function renderStrip(h: OverviewHealth = health(), logs: LogIndex = logsIndex()) {
  return render(
    <MemoryRouter>
      <HealthStrip health={h} logs={logs} />
    </MemoryRouter>,
  )
}

describe('HealthStrip 组件健康条', () => {
  it('五项各占一格，读数按当前状态拼：负载、流量、池能力、延迟与占用', () => {
    const { container } = renderStrip()
    const strip = within(container).getByRole('list', { name: '组件健康' })
    expect(strip.textContent).toContain('执行 1 个任务')
    expect(strip.textContent).toContain('并发上限 3')
    expect(strip.textContent).toContain('近 1 小时 12 个请求')
    expect(strip.textContent).toContain('2 台')
    expect(strip.textContent).toContain('工具 5/5')
    expect(strip.textContent).toContain('浏览器可用')
    expect(strip.textContent).toContain('延迟 2ms')
    expect(strip.textContent).toContain('连接 8/100')
    expect(strip.textContent).toContain('延迟 1ms')
    expect(strip.textContent).toContain('内存 2.0 KB')
    // 版本号这类不进读数的放悬停
    expect(within(container).getByTitle('PostgreSQL 17.2')).toBeInTheDocument()
    expect(within(container).getByTitle('Redis 7.2')).toBeInTheDocument()
  })

  it('状态不只靠颜色：每个状态都有读屏可读的名字（异常项「不可用」）', () => {
    const { container } = renderStrip(health({ proxy: { state: 'down', last_seen_at: null, last_request_at: null, requests_last_hour: null } }))
    // 其余四项正常，代理一项不可用
    expect(within(container).getAllByText('：正常，')).toHaveLength(4)
    expect(within(container).getByText('：不可用，')).toBeInTheDocument()
    // 从未运行过的代理不是「离线」，是「未运行」
    expect(within(container).getByText('未运行')).toBeInTheDocument()
  })

  it('runner 起了多份时逐台列出：日志文件名为序（编号按数值比），各台链到自己的日志', () => {
    const logs = logsIndex({ fileOf: (inst) => (inst === '2@a' ? 'runner-2' : inst === '10@a' ? 'runner-10' : undefined) })
    const h = health({
      runner: {
        state: 'ok',
        instances: [
          { host: 'a', pid: 10, started_at: '2026-06-02T00:00:00Z', concurrency: 4, active: 1, status: 'stopping' },
          { host: 'a', pid: 2, started_at: '2026-06-01T00:00:00Z', concurrency: 4, active: 2, status: 'active' },
        ],
      },
    })
    const { container } = renderStrip(h, logs)
    // 汇总行：两台的负载与停机数加总
    const strip = within(container).getByRole('list', { name: '组件健康' })
    expect(strip.textContent).toContain('执行 3 个任务')
    expect(strip.textContent).toContain('并发上限 8')
    expect(strip.textContent).toContain('2 个实例')
    expect(strip.textContent).toContain('1 个停机中')

    const rows = within(within(container).getByRole('list', { name: 'Runner 实例' })).getAllByRole('listitem')
    expect(rows).toHaveLength(2)
    // runner-10 排在 runner-2 之后：数字按数值比，不按字符串比
    expect(rows[0].textContent).toContain('runner-2')
    expect(rows[1].textContent).toContain('runner-10')
    // 停机中的那台状态有读屏名，读数带「停机中」
    expect(rows[1].textContent).toContain('：有隐患，')
    expect(rows[1].textContent).toContain('停机中')
    const links = within(within(container).getByRole('list', { name: 'Runner 实例' })).getAllByRole('link')
    expect(links[1].getAttribute('href')).toBe(`/logs?process=runner&instance=${encodeURIComponent('10@a')}`)
    // 启动时刻的悬停说明挂在行上
    expect(rows[1].getAttribute('title')).toMatch(/^10@a · 启动于/)
  })

  it('实例不在日志里、进程也没有日志时：名字退回短写实例，不给链接', () => {
    const h = health({
      runner: {
        state: 'ok',
        instances: [
          { host: 'host.example.com', pid: 2, started_at: '2026-06-01T00:00:00Z', concurrency: 3, active: 0, status: 'active' },
          { host: 'host.example.com', pid: 3, started_at: '2026-06-01T00:00:00Z', concurrency: 3, active: 0, status: 'active' },
        ],
      },
    })
    const logs = logsIndex({ componentLog: () => undefined, fileOf: () => undefined })
    const { container } = renderStrip(h, logs)
    const rows = within(within(container).getByRole('list', { name: 'Runner 实例' })).getAllByRole('listitem')
    // 短写的实例名：主机取第一段域名标签
    expect(rows[0].textContent).toContain('2@host')
    expect(within(within(container).getByRole('list', { name: 'Runner 实例' })).queryByRole('link')).toBeNull()
  })

  it('runner 读不到时如实写「读取失败」，不编造实例', () => {
    const { container } = renderStrip(health({ runner: { state: 'unknown', instances: [] } }), logsIndex())
    expect(within(container).getByText('读取失败')).toBeInTheDocument()
    expect(within(container).queryByRole('list', { name: 'Runner 实例' })).toBeNull()
  })

  it('代理在线：有流量报流量，没流量说明是一直没人用还是刚停下来', () => {
    const idle = renderStrip(health({ proxy: { state: 'ok', last_seen_at: '2026-06-10T08:00:00Z', last_request_at: '2026-06-10T07:30:00Z', requests_last_hour: 0 } }))
    expect(within(idle.container).getByText(/最近请求/)).toBeInTheDocument()
    const never = renderStrip(health({ proxy: { state: 'ok', last_seen_at: '2026-06-10T08:00:00Z', last_request_at: null, requests_last_hour: 0 } }))
    expect(within(never.container).getByText('从未收到请求')).toBeInTheDocument()
    const silent = renderStrip(health({ proxy: { state: 'ok', last_seen_at: '2026-06-10T08:00:00Z', last_request_at: null, requests_last_hour: null } }))
    expect(within(silent.container).getByText('在线')).toBeInTheDocument()
  })

  it('代理离线过：写明最后在线时刻；从未上报过就是「未运行」', () => {
    const seen = renderStrip(health({ proxy: { state: 'down', last_seen_at: new Date().toISOString(), last_request_at: null, requests_last_hour: null } }))
    expect(within(seen.container).getByText(/离线 · 最后在线 刚刚/)).toBeInTheDocument()
  })

  it('沙盒池：缺哪台说哪台，全不可达与未配置各是一句话', () => {
    const partial = renderStrip(health({ sandbox: { state: 'ok', reachable: 1, total: 3, down: ['b'], tools_installed: 4, tools_total: 5, browser: false } }))
    const pool = within(partial.container).getByRole('list', { name: '组件健康' })
    expect(pool.textContent).toContain('1/3 台可达')
    expect(pool.textContent).toContain('缺 b')
    expect(pool.textContent).toContain('工具 4/5')
    expect(pool.textContent).toContain('浏览器不可用')

    const unreachable = renderStrip(health({ sandbox: { state: 'ok', reachable: 0, total: 2, down: ['x', 'y'], tools_installed: 0, tools_total: 0, browser: false } }))
    expect(within(unreachable.container).getByText('2 台都不可达')).toBeInTheDocument()

    const unconfigured = renderStrip(health({ sandbox: { state: 'ok', reachable: 0, total: 0, down: [], tools_installed: 0, tools_total: 0, browser: false } }))
    expect(within(unconfigured.container).getByText('未配置沙盒')).toBeInTheDocument()
  })

  it('数据依赖连不上时写「连接失败」；往返不到 1 毫秒如实写 <1ms', () => {
    const down = renderStrip(health({ postgres: { state: 'down', version: '', latency_ms: 0, connections: 0, max_connections: 0 } }))
    expect(within(down.container).getByText('连接失败')).toBeInTheDocument()
    const fast = renderStrip(health({ postgres: { state: 'ok', version: '17.2', latency_ms: 0.5, connections: 8, max_connections: 100 } }))
    expect(within(fast.container).getByText('延迟 <1ms')).toBeInTheDocument()
  })

  it('Redis 未设内存上限时只报用量，不画蛇添足除以 0', () => {
    const { container } = renderStrip(health({ redis: { state: 'ok', version: '7.2', latency_ms: 1, used_memory_bytes: 2048, max_memory_bytes: 0 } }))
    const redisCell = within(container).getByTitle('Redis 7.2')
    expect(within(redisCell).getByText('内存 2.0 KB')).toBeInTheDocument()
    expect(redisCell.textContent).not.toContain('/')
  })

  it('有日志的进程项链到自己的日志，数据依赖不链', () => {
    const { container } = renderStrip()
    const links = within(container).getAllByRole('link').map((l) => l.getAttribute('href'))
    expect(links).toContain('/logs?process=runner')
    expect(links).toContain('/logs?process=proxy')
    expect(links).toContain('/logs?process=sandbox')
    for (const href of links) {
      expect(href).not.toMatch(/postgres|redis/i)
    }
  })

  it('没有日志的部署：进程项不链，健康条照样立着', () => {
    const { container } = renderStrip(health(), logsIndex({ componentLog: () => undefined }))
    expect(within(container).queryByRole('link')).toBeNull()
    expect(within(container).getByRole('list', { name: '组件健康' }).textContent).toContain('Runner')
  })
})
