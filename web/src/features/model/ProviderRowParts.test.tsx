import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { ProviderConfig } from '@/api/types'
import { DEFAULT_CONTEXT_WINDOW, DEFAULT_MAX_TOKENS } from './providerRules'
import { RowDeleteButton, RowHeader } from './ProviderRowParts'

function prov(over: Partial<ProviderConfig> = {}): ProviderConfig {
  return {
    code: 'deepseek',
    display_name: '深度求索',
    type: 'openai_chat_completions',
    base_url: 'https://api.deepseek.com',
    default_model: 'deepseek-chat',
    key_present: true,
    auth_scheme: 'bearer',
    output_limit_param: 'max_tokens',
    max_tokens: DEFAULT_MAX_TOKENS,
    reasoning_effort: '',
    supports_tools: true,
    supports_vision: false,
    context_window: DEFAULT_CONTEXT_WINDOW,
    concurrency: 4,
    description: '',
    sort_order: 0,
    enabled: true,
    ...over,
  }
}

describe('RowHeader 行头', () => {
  it('显示名称、协议中文名、默认模型与地址；展开态标 aria-expanded', () => {
    const onToggle = vi.fn()
    const { rerender } = render(<RowHeader p={prov()} expanded={false} onToggle={onToggle} />)
    expect(screen.getByText('深度求索')).toBeTruthy()
    // 协议 TYPE_LABEL 的中文名（OpenAI Chat Completions）
    expect(screen.getByText('OpenAI Chat Completions')).toBeTruthy()
    expect(screen.getByText('deepseek-chat')).toBeTruthy()
    expect(screen.getByRole('button').getAttribute('aria-expanded')).toBe('false')
    rerender(<RowHeader p={prov()} expanded onToggle={onToggle} />)
    expect(screen.getByRole('button').getAttribute('aria-expanded')).toBe('true')
  })

  it('点行头切换展开', async () => {
    const user = userEvent.setup()
    const onToggle = vi.fn()
    render(<RowHeader p={prov()} expanded={false} onToggle={onToggle} />)
    await user.click(screen.getByRole('button'))
    expect(onToggle).toHaveBeenCalledOnce()
  })

  it('未注入密钥时给出警示标记；已停用的行说明已停用', () => {
    render(<RowHeader p={prov({ key_present: false, enabled: false })} expanded={false} onToggle={vi.fn()} />)
    expect(screen.getByRole('img', { name: '密钥未注入' })).toBeTruthy()
    expect(screen.getByText('已停用')).toBeTruthy()
  })

  it('密钥在、启用的行没有这两个标记', () => {
    render(<RowHeader p={prov()} expanded={false} onToggle={vi.fn()} />)
    expect(screen.queryByRole('img', { name: '密钥未注入' })).not.toBeInTheDocument()
    expect(screen.queryByText('已停用')).not.toBeInTheDocument()
  })
})

describe('RowDeleteButton 行级删除钮', () => {
  it('首击进入确认态（变红、文案变化），再击才删', async () => {
    const user = userEvent.setup()
    const onArm = vi.fn()
    const onConfirm = vi.fn()
    const { rerender } = render(
      <RowDeleteButton code="deepseek" confirming={false} disabled={false} onArm={onArm} onConfirm={onConfirm} />,
    )
    const btn = () => screen.getByRole('button', { name: '删除 provider deepseek' })
    await user.click(btn())
    expect(onArm).toHaveBeenCalledOnce()
    expect(onConfirm).not.toHaveBeenCalled()
    rerender(<RowDeleteButton code="deepseek" confirming disabled={false} onArm={onArm} onConfirm={onConfirm} />)
    const confirming = screen.getByRole('button', { name: '确认删除 deepseek' })
    expect(confirming.textContent).toContain('确认删除？')
    await user.click(confirming)
    expect(onConfirm).toHaveBeenCalledOnce()
  })

  it('禁用时不响应', async () => {
    const user = userEvent.setup()
    const onArm = vi.fn()
    render(<RowDeleteButton code="p" confirming={false} disabled onArm={onArm} onConfirm={vi.fn()} />)
    await user.click(screen.getByRole('button', { name: '删除 provider p' }))
    expect(onArm).not.toHaveBeenCalled()
  })
})
