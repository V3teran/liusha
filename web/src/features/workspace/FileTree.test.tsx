import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { WorkspaceEntry } from '@/api/workspaces'
import { FileTree } from './FileTree'

const entry = (path: string, isDir = false, label?: string): WorkspaceEntry => ({
  path,
  depth: path.split('/').length - (isDir ? 1 : 0),
  size: 8,
  is_dir: isDir,
  mod_time: '2026-11-01T10:00:00Z',
  label,
})

function renderTree(over: Partial<Parameters<typeof FileTree>[0]> = {}) {
  const props = {
    entries: [] as WorkspaceEntry[],
    selected: null as string | null,
    collapsed: new Set<string>(),
    onToggleDir: vi.fn(),
    onSelect: vi.fn(),
    onDownload: vi.fn(),
    onDelete: vi.fn(),
    ...over,
  }
  render(<FileTree {...props} />)
  return props
}

describe('FileTree 文件树', () => {
  it('目录行可展开收起：点击回调 onToggleDir，aria-expanded 反映折叠状态', async () => {
    const user = userEvent.setup()
    const props = renderTree({
      entries: [entry('批次一/', true, '批次一'), entry('批次二/', true, '批次二')],
      collapsed: new Set(['批次二/']),
    })
    const open = screen.getByRole('button', { name: '批次一' })
    expect(open.getAttribute('aria-expanded')).toBe('true')
    const folded = screen.getByRole('button', { name: '批次二' })
    expect(folded.getAttribute('aria-expanded')).toBe('false')

    await user.click(open)
    expect(props.onToggleDir).toHaveBeenCalledWith('批次一/')
  })

  it('文件行：点击回调 onSelect（带完整路径），选中行 aria-current', async () => {
    const user = userEvent.setup()
    const props = renderTree({ entries: [entry('b/t/out/poc.py')], selected: 'b/t/out/poc.py' })
    const row = screen.getByRole('button', { name: 'poc.py' })
    expect(row.getAttribute('aria-current')).toBe('true')
    await user.click(row)
    expect(props.onSelect).toHaveBeenCalledWith('b/t/out/poc.py')
  })

  it('未选中的文件行不标 aria-current', () => {
    renderTree({ entries: [entry('b/t/out/poc.py')], selected: null })
    expect(screen.getByRole('button', { name: 'poc.py' }).getAttribute('aria-current')).toBeNull()
  })

  it('下载与删除各是一个按钮，可访问名带显示名，回调带完整路径', async () => {
    const user = userEvent.setup()
    const props = renderTree({ entries: [entry('b/t/out/poc.py')] })
    await user.click(screen.getByRole('button', { name: '下载 b/t/out/poc.py' }))
    expect(props.onDownload).toHaveBeenCalledWith('b/t/out/poc.py')
    await user.click(screen.getByRole('button', { name: '删除 b/t/out/poc.py' }))
    expect(props.onDelete).toHaveBeenCalledWith('b/t/out/poc.py')
  })

  it('目录的下载与删除可访问名用显示名（批次/任务层）', async () => {
    const user = userEvent.setup()
    const props = renderTree({ entries: [entry('uuid-a/uuid-b/', true, '扫描目标')] })
    await user.click(screen.getByRole('button', { name: '下载 扫描目标' }))
    expect(props.onDownload).toHaveBeenCalledWith('uuid-a/uuid-b/')
    await user.click(screen.getByRole('button', { name: '删除 扫描目标' }))
    expect(props.onDelete).toHaveBeenCalledWith('uuid-a/uuid-b/')
  })

  it('批次/任务目录显示接口给的显示名，超 36 字截断加省略号', () => {
    const long = '这是一个特别特别长的任务目标，用来验证三十六字截断的处理是否正确加上后续文字'
    renderTree({ entries: [entry('uuid-a/', true, long), entry('uuid-b/uuid-c/', true, '任务目标')] })
    expect(screen.getByRole('button', { name: long.slice(0, 36) + '…' })).toBeTruthy()
    // 两段路径的任务目录同样用显示名
    expect(screen.getByRole('button', { name: '任务目标' })).toBeTruthy()
  })

  it('没有显示名的目录与更深层目录只显示自己的末段名', () => {
    renderTree({ entries: [entry('b/t/out/', true), entry('b/t/out/sub/', true)] })
    // out 目录路径三段（超过批次/任务层）：显示末段
    expect(screen.getByRole('button', { name: 'out' })).toBeTruthy()
    expect(screen.getByRole('button', { name: 'sub' })).toBeTruthy()
  })

  it('行悬停 title 与显示名同一套语义：显示名优先，否则剥 UUID 的完整路径', () => {
    const batchId = '8f0e1234-5678-4abc-9def-0123456789ab'
    renderTree({
      entries: [entry(`${batchId}/`, true, '批次标题'), entry(`${batchId}/task/out/poc.py`)],
    })
    // 目录行文本是显示名，title 也是显示名
    expect(screen.getByTitle('批次标题')).toBeTruthy()
    // 文件行 title 是剥掉 UUID 前缀后的相对路径（原始路径不进界面）
    expect(screen.getByTitle('task/out/poc.py')).toBeTruthy()
  })
})
