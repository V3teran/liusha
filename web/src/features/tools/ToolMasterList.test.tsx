import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { Tool, ToolKind } from '@/api/types'
import { groupTools, KIND_SEGMENTS, ToolMasterList, type KindFilter } from './ToolMasterList'

function tool(over: Partial<Tool> = {}): Tool {
  return {
    name: 'command_run',
    kind: 'function',
    category: 'exec',
    category_name: '命令执行',
    description: '在沙盒里执行命令。',
    sort_order: 1,
    availability: 'available',
    ...over,
  }
}

describe('groupTools 两级分组', () => {
  it('function 段固定在前、段内分类按首见顺序（后端已按 sort_order 排好）', () => {
    const groups = groupTools([
      tool({ name: 'b_cli', kind: 'cli', category: 'net', category_name: '网络' }),
      tool({ name: 'a_fn', category: 'web', category_name: '网页' }),
      tool({ name: 'b_fn', category: 'exec', category_name: '命令执行' }),
      tool({ name: 'a_cli', kind: 'cli', category: 'recon', category_name: '侦察' }),
    ])
    expect(groups.map((g) => g.kind)).toEqual(['function', 'cli'])
    expect(groups[0].categories.map((c) => [c.category, c.tools.map((t) => t.name)])).toEqual([
      ['web', ['a_fn']],
      ['exec', ['b_fn']],
    ])
    expect(groups[1].categories.map((c) => c.category)).toEqual(['net', 'recon'])
  })

  it('空目录给空数组，页面落空态', () => {
    expect(groupTools([])).toEqual([])
  })
})

function renderList(over: Partial<Parameters<typeof ToolMasterList>[0]> = {}) {
  const props = {
    groups: [
      {
        kind: 'function' as ToolKind,
        categories: [{ category: 'exec', tools: [tool(), tool({ name: 'web_fetch', category: 'web', category_name: '网页', sort_order: 2 })] }],
      },
    ],
    segments: KIND_SEGMENTS,
    kind: '' as KindFilter,
    onKind: vi.fn(),
    loading: false,
    error: '',
    onRetry: vi.fn(),
    empty: false,
    filtered: false,
    selected: 'command_run',
    onSelect: vi.fn(),
    ...over,
  }
  const view = render(<ToolMasterList {...props} />)
  return { ...props, unmount: view.unmount }
}

describe('ToolMasterList 状态', () => {
  it('种类段固定三档，当前段按下，点击交给 onKind', async () => {
    const user = userEvent.setup()
    const props = renderList({ kind: '' })
    const labels = screen.getAllByRole('button', { name: /全部|内部工具|外部工具/ }).map((b) => b.textContent)
    expect(labels).toEqual(['全部', '内部工具', '外部工具'])
    expect(screen.getByRole('button', { name: '全部' }).getAttribute('aria-pressed')).toBe('true')

    await user.click(screen.getByRole('button', { name: '外部工具' }))
    expect(props.onKind).toHaveBeenCalledWith('cli')
  })

  it('加载中与失败各有交代，重试交给 onRetry', async () => {
    const user = userEvent.setup()
    const { unmount } = renderList({ loading: true })
    expect(screen.getByText('加载中…')).toBeTruthy()
    unmount()

    cleanup()
    const { onRetry } = renderList({ error: '读取工具失败' })
    expect(screen.getByRole('alert').textContent).toContain('读取工具失败')
    await user.click(screen.getByRole('button', { name: '重试' }))
    expect(onRetry).toHaveBeenCalledTimes(1)
  })

  it('空目录与筛选后无匹配是两种空态', () => {
    const { unmount } = renderList({ groups: [], empty: true, filtered: false })
    expect(screen.getByText('暂无工具')).toBeTruthy()
    expect(screen.getByText('工具目录在服务启动时同步，请查看 api 日志。')).toBeTruthy()
    unmount()

    cleanup()
    renderList({ groups: [], empty: true, filtered: true })
    expect(screen.getByText('没有匹配的工具')).toBeTruthy()
  })
})

describe('ToolMasterList 选择', () => {
  it('行给名称与描述，选中行按下；点击交给 onSelect', async () => {
    const user = userEvent.setup()
    const props = renderList()
    const row = screen.getByRole('button', { name: /command_run/ })
    expect(row.getAttribute('aria-pressed')).toBe('true')
    expect(screen.getByRole('button', { name: /web_fetch/ }).getAttribute('aria-pressed')).toBe('false')

    await user.click(screen.getByRole('button', { name: /web_fetch/ }))
    expect(props.onSelect).toHaveBeenCalledWith('web_fetch')
  })

  it('沙盒没装的工具标注原因', () => {
    renderList({
      groups: [{ kind: 'cli', categories: [{ category: 'recon', tools: [tool({ name: 'nmap', kind: 'cli', category_name: '侦察', availability: 'not_installed' })] }] }],
    })
    expect(screen.getByText('未安装')).toBeTruthy()
  })

  it('键盘 ↑↓ 沿可视顺序移动选中，两端停住不越界', () => {
    const groups = [
      { kind: 'function' as ToolKind, categories: [{ category: 'exec', tools: [tool(), tool({ name: 'web_fetch' })] }] },
      { kind: 'cli' as ToolKind, categories: [{ category: 'recon', tools: [tool({ name: 'nmap', kind: 'cli', category_name: '侦察' })] }] },
    ]
    const base = {
      groups, segments: KIND_SEGMENTS, kind: '' as KindFilter, onKind: vi.fn(),
      loading: false, error: '', onRetry: vi.fn(), empty: false, filtered: false,
    }
    // 页面收到 onSelect 后把选中写回 props（这里用 rerender 模拟），序列才能沿可视顺序推进
    let selected = 'command_run'
    const onSelect = vi.fn((name: string) => {
      selected = name
      view.rerender(<ToolMasterList {...base} selected={selected} onSelect={onSelect} />)
    })
    const view = render(<ToolMasterList {...base} selected={selected} onSelect={onSelect} />)
    const region = screen.getByRole('region', { name: '工具列表' })

    fireEvent.keyDown(region, { key: 'ArrowDown' })
    expect(screen.getByRole('button', { name: /web_fetch/ }).getAttribute('aria-pressed')).toBe('true')
    fireEvent.keyDown(region, { key: 'ArrowDown' })
    expect(screen.getByRole('button', { name: /nmap/ }).getAttribute('aria-pressed')).toBe('true')
    // 已在末行：往下停住不越界
    fireEvent.keyDown(region, { key: 'ArrowDown' })
    expect(screen.getByRole('button', { name: /nmap/ }).getAttribute('aria-pressed')).toBe('true')

    fireEvent.keyDown(region, { key: 'ArrowUp' })
    expect(screen.getByRole('button', { name: /web_fetch/ }).getAttribute('aria-pressed')).toBe('true')
    fireEvent.keyDown(region, { key: 'ArrowUp' })
    fireEvent.keyDown(region, { key: 'ArrowUp' })
    // 回到第一行再往上：停在原地
    expect(screen.getByRole('button', { name: /command_run/ }).getAttribute('aria-pressed')).toBe('true')
  })
})
