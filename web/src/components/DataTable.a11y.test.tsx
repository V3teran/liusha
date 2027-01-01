import { describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createColumnHelper } from '@tanstack/react-table'
import { useState } from 'react'
import { useListKeyboardNav } from '@/hooks/useListKeyboardNav'
import { DataTable } from './DataTable'

interface Row {
  id: string
  name: string
}
const col = createColumnHelper<Row>()
const columns = [col.accessor('name', { header: '名称', cell: (c) => <button type="button">复制 {c.getValue()}</button> })]

// 可选行表格走 WAI-ARIA grid 模式：表格本身是 grid，行保持原生 row 语义——
// 选中态 aria-selected 在 row 上合法，单元格内允许放交互控件（复制按钮等）。
// role="button" 行既不允许 aria-selected，也不允许嵌套可聚焦元素（axe critical/serious）。
describe('DataTable 无障碍语义', () => {
  it('可点击行：table 为具名 grid，行为 row 且携带 aria-selected，不再是 button', () => {
    render(
      <DataTable<Row>
        rows={[{ id: 'a', name: 'A' }, { id: 'b', name: 'B' }]}
        columns={columns as never}
        loading={false}
        emptyNoun="数据" emptyHint=""
        selectedId="b"
        onRowClick={vi.fn()}
        ariaLabel="测试列表"
      />,
    )
    const grid = screen.getByRole('grid', { name: '测试列表' })
    const rows = Array.from(grid.querySelectorAll('tbody tr'))
    expect(rows).toHaveLength(2)
    for (const r of rows) expect(r.getAttribute('role')).toBeNull()
    expect(rows[1].getAttribute('aria-selected')).toBe('true')
    expect(rows[0].getAttribute('aria-selected')).toBe('false')
  })

  it('方向键同步选中、焦点和滚动，回车打开新行；不接管行内控件的方向键', async () => {
    const user = userEvent.setup()
    const rows = [{ id: 'a', name: 'A' }, { id: 'b', name: 'B' }]
    const open = vi.fn()
    function List() {
      const [selected, setSelected] = useState<string | null>('a')
      const { onListKeyDown } = useListKeyboardNav(rows, selected, setSelected)
      return (
        <div onKeyDown={onListKeyDown}>
          <DataTable rows={rows} columns={columns} loading={false} emptyNoun="数据" emptyHint=""
            selectedId={selected} onRowClick={open} ariaLabel="测试列表" />
        </div>
      )
    }
    render(<List />)
    const first = screen.getByRole('row', { selected: true })
    const second = screen.getByRole('row', { selected: false })
    second.scrollIntoView = vi.fn()
    first.focus()
    await user.keyboard('{ArrowDown}')
    expect(second).toHaveAttribute('aria-selected', 'true')
    expect(second).toHaveFocus()
    expect(second.scrollIntoView).toHaveBeenCalledWith({ block: 'nearest', inline: 'nearest' })
    await user.keyboard('{Enter}')
    expect(open).toHaveBeenCalledWith(rows[1])
    const button = screen.getByRole('button', { name: '复制 B' })
    button.focus()
    await user.keyboard('{ArrowUp}')
    expect(button).toHaveFocus()
    expect(second).toHaveAttribute('aria-selected', 'true')
  })

  it('不可点击：普通 table，行无选中语义', () => {
    render(<DataTable<Row> rows={[{ id: 'a', name: 'A' }]} columns={columns as never} loading={false} emptyNoun="数据" emptyHint="" />)
    expect(screen.queryByRole('grid')).toBeNull()
    expect(screen.getByRole('table')).toBeTruthy()
  })

  // 行内的控件自己处理 Enter / 空格：行级处理器只在行本身拿着焦点时接手。曾在冒泡上来的
  // keydown 里 preventDefault 并打开详情，按钮的键盘激活被取消（任务行的「停止任务」按 Enter 没反应）。
  it('焦点在行内按钮上按 Enter：执行按钮，不打开行', async () => {
    const user = userEvent.setup()
    const onRowClick = vi.fn()
    const onAct = vi.fn()
    const actionColumns = [col.accessor('name', { header: '名称', cell: (c) => (
      // 与真实的操作列一样拦下点击冒泡（点击不打开行由列自己负责）
      <button type="button" onClick={(e) => { e.stopPropagation(); onAct() }}>操作 {c.getValue()}</button>
    ) })]
    render(
      <DataTable<Row>
        rows={[{ id: 'a', name: 'A' }]}
        columns={actionColumns as never}
        loading={false}
        emptyNoun="数据" emptyHint=""
        onRowClick={onRowClick}
        ariaLabel="测试列表"
      />,
    )
    screen.getByRole('button', { name: '操作 A' }).focus()
    await user.keyboard('{Enter}')
    expect(onAct).toHaveBeenCalledTimes(1)
    expect(onRowClick).not.toHaveBeenCalled()

    // 行本身拿着焦点时照常打开
    screen.getByRole('grid').querySelector<HTMLElement>('tbody tr')!.focus()
    await user.keyboard('{Enter}')
    expect(onRowClick).toHaveBeenCalledTimes(1)
  })
})
