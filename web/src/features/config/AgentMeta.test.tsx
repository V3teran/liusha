import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { AgentListItem } from '@/api/types'
import { AgentMeta } from './AgentMeta'

const agent = {
  code: 'executor',
  name: '执行者',
  function_tools: ['command_run', 'http_request'],
  cli_tools: ['*'],
  skills: ['xss'],
  max_iterations: 200,
} as AgentListItem

describe('AgentMeta 智能体卡片底部的配置概要', () => {
  it('名单规模按成员数显示，含 * 显示全部', () => {
    render(<AgentMeta agent={agent} />)
    expect(screen.getByText('内部工具').nextElementSibling?.textContent).toBe('2')
    expect(screen.getByText('外部工具').nextElementSibling?.textContent).toBe('全部')
    expect(screen.getByText('技能').nextElementSibling?.textContent).toBe('1')
  })

  it('每轮步数为 0 时显示不限', () => {
    render(<AgentMeta agent={{ ...agent, max_iterations: 0 }} />)
    expect(screen.getByText('每轮步数').nextElementSibling?.textContent).toBe('不限')
  })

  it('每轮步数带「至多」前缀', () => {
    render(<AgentMeta agent={agent} />)
    expect(screen.getByText('每轮步数').nextElementSibling?.textContent).toBe('至多 200')
  })
})
