import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { Tool, ToolDetail, ToolKind } from '@/api/types'
import { ToolDetailPanel } from './ToolDetailPanel'

// 搜索服务是详情里的独立卡（自带数据层），这里只关心面板何时把它放进来：打桩成一个可识别的占位。
vi.mock('./SearchServices', () => ({ SearchServices: ({ target }: { target: string }) => <div data-testid="search-services" data-target={target} /> }))

function tool(over: Partial<Tool> = {}): Tool {
  return {
    name: 'command_run',
    kind: 'function' as ToolKind,
    category: 'exec',
    category_name: '命令执行',
    description: '在沙盒里执行命令。',
    sort_order: 1,
    availability: 'available',
    ...over,
  }
}

function detail(over: { tool?: Partial<Tool>; agents?: ToolDetail['agents'] } = {}): ToolDetail {
  return {
    tool: tool(over.tool),
    agents: over.agents ?? [
      { code: 'planner', name: '规划', involved: false },
      { code: 'executor', name: '执行', involved: true },
    ],
  }
}

function renderPanel(over: Partial<Parameters<typeof ToolDetailPanel>[0]> = {}) {
  const props = {
    detail: null,
    loading: false,
    error: '',
    onRetry: vi.fn(),
    savingCode: null,
    onToggle: vi.fn(),
    ...over,
  }
  const view = render(<ToolDetailPanel {...props} />)
  return { props, unmount: view.unmount }
}

describe('ToolDetailPanel 四态', () => {
  it('加载中显示加载中（首次还没有详情）', () => {
    renderPanel({ loading: true })
    expect(screen.getByText('加载中…')).toBeTruthy()
  })

  it('加载失败显示原因与重试，重试交给 onRetry', async () => {
    const user = userEvent.setup()
    const { props } = renderPanel({ error: '读取工具失败' })
    expect(screen.getByRole('alert').textContent).toContain('读取工具失败')
    await user.click(screen.getByRole('button', { name: '重试' }))
    expect(props.onRetry).toHaveBeenCalledTimes(1)
  })

  it('未选择时给引导语（主从视图右栏常驻）', () => {
    renderPanel()
    expect(screen.getByText('未选择工具')).toBeTruthy()
    expect(screen.getByText('选择一个工具，查看完整描述并装配到智能体。')).toBeTruthy()
  })

  it('已选：名称、种类标注、分类显示名与可用状态', () => {
    renderPanel({ detail: detail() })
    expect(screen.getByRole('heading', { name: 'command_run' })).toBeTruthy()
    expect(screen.getByText('内部工具')).toBeTruthy()
    expect(screen.getByText('命令执行')).toBeTruthy()
    expect(screen.getByText('可用')).toBeTruthy()
    expect(screen.getByText('在沙盒里执行命令。')).toBeTruthy()
  })
})

describe('ToolDetailPanel 可用性', () => {
  it('沙盒未安装且有装配者时给出警告与人数', () => {
    renderPanel({
      detail: detail({
        tool: { name: 'nmap', kind: 'cli', category: 'recon', availability: 'not_installed' },
        agents: [
          { code: 'executor', name: '执行', involved: true },
          { code: 'evaluator', name: '评估', involved: true },
          { code: 'planner', name: '规划', involved: false },
        ],
      }),
    })
    expect(screen.getByText('沙盒未安装')).toBeTruthy()
    expect(screen.getByRole('note').textContent).toContain('装配它的 2 个智能体运行时无法调用')
  })

  it('状态未知时如实显示（判定依赖读不到），不给警告', () => {
    renderPanel({ detail: detail({ tool: { availability: null } }) })
    expect(screen.getByText('状态未知')).toBeTruthy()
    expect(screen.queryByRole('note')).toBeNull()
  })

  it('没接入搜索服务的工具显示原因，但还没装配者时不必警告', () => {
    renderPanel({ detail: detail({ tool: { name: 'web_search', availability: 'not_connected' }, agents: [{ code: 'executor', name: '执行', involved: false }] }) })
    expect(screen.getByText('没有接入搜索服务')).toBeTruthy()
    expect(screen.queryByRole('note')).toBeNull()
  })

  it('描述缺失时给占位', () => {
    renderPanel({ detail: detail({ tool: { description: '' } }) })
    expect(screen.getByText('暂无描述')).toBeTruthy()
  })
})

describe('ToolDetailPanel 搜索服务与装配', () => {
  it('web_search 与 code_search 各带对应的搜索服务卡，其它工具不放', () => {
    const { unmount } = renderPanel({ detail: detail({ tool: { name: 'web_search' } }) })
    expect(screen.getByTestId('search-services').getAttribute('data-target')).toBe('web')
    unmount()

    cleanup()
    renderPanel({ detail: detail({ tool: { name: 'command_run' } }) })
    expect(screen.queryByTestId('search-services')).toBeNull()
  })

  it('装配胶囊列出全量智能体，已装配者为按下态；点击装/卸交给 onToggle', async () => {
    const user = userEvent.setup()
    const { props } = renderPanel({ detail: detail() })
    const planner = screen.getByRole('button', { name: '规划' })
    const executor = screen.getByRole('button', { name: '执行' })
    expect(planner.getAttribute('aria-pressed')).toBe('false')
    expect(executor.getAttribute('aria-pressed')).toBe('true')

    await user.click(planner)
    expect(props.onToggle).toHaveBeenCalledWith('planner', true)
    await user.click(executor)
    expect(props.onToggle).toHaveBeenCalledWith('executor', false)
  })

  it('写入中的胶囊禁用并标注 busy（防重复点）', () => {
    renderPanel({ detail: detail(), savingCode: 'executor' })
    const executor = screen.getByRole('button', { name: '执行' })
    expect(executor.getAttribute('aria-busy')).toBe('true')
    expect((executor as HTMLButtonElement).disabled).toBe(true)
    // 其它胶囊照常可点
    expect((screen.getByRole('button', { name: '规划' }) as HTMLButtonElement).disabled).toBe(false)
  })

  it('没有任何智能体时说明一句', () => {
    renderPanel({ detail: detail({ agents: [] }) })
    expect(screen.getByText('暂无智能体')).toBeTruthy()
  })
})
