import { useState, type ComponentProps } from 'react'
import { describe, expect, it } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { ToolCallCard } from './ToolCallCard'

type Props = Omit<ComponentProps<typeof ToolCallCard>, 'open' | 'onToggle'>

// 展开状态由时间线持有；单独测这张卡时用一个最小的持态外壳。
function Show(props: Props) {
  const [open, setOpen] = useState(false)
  return <ToolCallCard {...props} open={open} onToggle={() => setOpen((o) => !o)} />
}

describe('ToolCallCard', () => {
  it('渲染工具名，默认折叠不显示参数', () => {
    render(<Show tool="command_run" args='{"cmd":"ls"}' />)
    expect(screen.getByText('command_run')).toBeTruthy()
    expect(screen.queryByText(/"cmd"/)).toBeNull()
  })

  it('点击展开显示美化后的参数 JSON', async () => {
    const user = userEvent.setup()
    render(<Show tool="command_run" args='{"cmd":"ls"}' />)
    await user.click(screen.getByText('command_run'))
    expect(screen.getByText(/"cmd": "ls"/)).toBeTruthy()
  })

  it('展开状态可由外部置位（时间线持有，卡换位置重挂后照旧展开）', () => {
    render(<ToolCallCard tool="command_run" args='{"cmd":"ls"}' open onToggle={() => {}} />)
    expect(screen.getByText(/"cmd": "ls"/)).toBeTruthy()
  })

  it('空对象参数视为无参数，展开后不渲染 pre', async () => {
    const user = userEvent.setup()
    const { container } = render(<Show tool="noop" args="{}" />)
    await user.click(screen.getByText('noop'))
    expect(container.querySelector('pre')).toBeNull()
  })

  it('非法 JSON 参数原样展示', async () => {
    const user = userEvent.setup()
    render(<Show tool="raw" args="not-json" />)
    await user.click(screen.getByText('raw'))
    expect(screen.getByText('not-json')).toBeTruthy()
  })

  it('身份色落在左侧色条上，卡内不重复身份标签（归属由它所在的轮卡表明）', () => {
    const { container } = render(<Show tool="x" args="" accent="#8b5cf6" />)
    expect(container.querySelector('[data-card="tool-call"] button')?.getAttribute('style')).toContain('rgb(139, 92, 246)')
    expect(screen.queryByText('执行')).toBeNull()
  })

  it('空参数字符串不渲染展开内容', async () => {
    const user = userEvent.setup()
    const { container } = render(<Show tool="x" args="" />)
    await user.click(screen.getByText('x'))
    expect(container.querySelector('pre')).toBeNull()
  })

  it('执行中态：spinner 替换状态点 + 「执行中…」提示', () => {
    const { container } = render(<Show tool="browser_drive" args="" accent="#059669" running />)
    expect(screen.getByText('执行中…')).toBeTruthy()
    expect(container.querySelector('.animate-spin')).toBeTruthy()
    expect(container.querySelector('[data-card="tool-call"]')?.getAttribute('data-running')).toBe('true')
  })

  it('非执行中态无 spinner 与提示', () => {
    const { container } = render(<Show tool="x" args="" />)
    expect(screen.queryByText('执行中…')).toBeNull()
    expect(container.querySelector('.animate-spin')).toBeNull()
  })

  it('有结果时收起态显示耗时与结果预览（空白折叠、超长截断）', () => {
    const { rerender } = render(<Show tool="command_run" args="" result={{ text: 'a\n\n  b   c', durationMs: 16400, err: '' }} />)
    expect(screen.getByText('16.4s')).toBeTruthy()
    expect(screen.getByText('a b c')).toBeTruthy()
    rerender(<Show tool="command_run" args="" result={{ text: 'x'.repeat(200), durationMs: 120, err: '' }} />)
    expect(screen.getByText('120ms')).toBeTruthy()
    expect(screen.getByText(/…$/)).toBeTruthy()
  })

  it('展开后输出为 JSON 时按缩进排开；失败的显示错误', async () => {
    const user = userEvent.setup()
    const { container, rerender } = render(<Show tool="x" args="" result={{ text: '{"ok":true}', durationMs: 1, err: '' }} />)
    await user.click(screen.getByText('x'))
    expect(screen.getByText(/"ok": true/)).toBeTruthy()
    rerender(<Show tool="x" args="" result={{ text: '', durationMs: 1, err: 'boom' }} />)
    expect(container.querySelector('[data-card="tool-call"]')?.getAttribute('data-error')).toBe('true')
    expect(screen.getByText('错误')).toBeTruthy()
  })

  // 时间线上存的是预览：被截过的（服务端在省略处留下记号）在标题上写明，与完整记录分得清；没截过的不写。
  it('参数与输出被截过时标题写明「已截断预览」，没截过的不写', () => {
    const mark = '…（中间省略 1234 字）…'
    const { rerender } = render(
      <ToolCallCard tool="x" args={`{"cmd":"${mark}"}`} open onToggle={() => {}} result={{ text: `head${mark}tail`, durationMs: 1, err: '' }} />,
    )
    expect(screen.getByText('参数 · 已截断预览')).toBeTruthy()
    expect(screen.getByText('输出 · 已截断预览')).toBeTruthy()
    rerender(<ToolCallCard tool="x" args='{"cmd":"ls"}' open onToggle={() => {}} result={{ text: 'ok', durationMs: 1, err: '' }} />)
    expect(screen.getByText('参数')).toBeTruthy()
    expect(screen.getByText('输出')).toBeTruthy()
    expect(screen.queryByText(/已截断预览/)).toBeNull()
  })
})
