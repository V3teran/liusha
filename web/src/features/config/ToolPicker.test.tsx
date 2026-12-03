import { describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { ToolPicker, type PickerCandidate } from './ToolPicker'

const catalog: PickerCandidate[] = [
  { name: 'nmap', category: 'recon', category_name: '侦察', description: '端口扫描', availability: 'available' },
  { name: 'sqlmap', category: 'injection', category_name: '注入', description: 'SQL 注入', availability: 'not_installed' },
  { name: 'ffuf', category: 'discovery', category_name: '发现', description: '目录爆破', availability: 'not_installed' },
  { name: 'web_search', category: 'web', category_name: '公开网页', description: '检索', availability: 'not_connected' },
]

describe('ToolPicker', () => {
  it('不可用的工具标出原因，并统计已允许但不可用的数量', () => {
    render(
      <ToolPicker
        catalog={catalog}
        draft={{ all: false, checked: ['nmap', 'sqlmap', 'web_search'] }}
        onToggle={vi.fn()}
        emptyHint=""
      />,
    )
    // 已允许的 sqlmap（未安装）与 web_search（未接入）不可用；ffuf 未安装但未允许，不计入。
    expect(screen.getByText(/2 个已允许的工具当前不可用/)).toBeTruthy()
    expect(screen.getByRole('button', { name: 'sqlmap · 未安装' }).getAttribute('aria-pressed')).toBe('true')
    expect(screen.getByRole('button', { name: 'web_search · 未接入' }).getAttribute('aria-pressed')).toBe('true')
    expect(screen.getByRole('button', { name: 'ffuf · 未安装' }).getAttribute('aria-pressed')).toBe('false')
    expect(screen.getByRole('button', { name: 'nmap' })).toBeTruthy()
  })

  it('全部可用或状态未知时不提示', () => {
    const unknown = catalog.map((t) => ({ ...t, availability: null }))
    render(<ToolPicker catalog={unknown} draft={{ all: true, checked: ['nmap', 'sqlmap', 'ffuf'] }} onToggle={vi.fn()} emptyHint="" />)
    expect(screen.queryByText(/当前不可用/)).toBeNull()
    expect(screen.queryByText(/未安装|未接入/)).toBeNull()
  })
})
