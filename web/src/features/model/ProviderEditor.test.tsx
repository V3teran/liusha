import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'
import type { ProviderConfig } from '@/api/types'
import { DEFAULT_CONTEXT_WINDOW, DEFAULT_MAX_TOKENS } from './providerRules'
import { ProviderEditor } from './ProviderEditor'

// 表单主体与诊断面板是编辑器装进来的内容，打桩只留壳（主体照常渲染传入的诊断位）
vi.mock('./providerForm', () => ({
  ProviderFormBody: (p: { draft: ProviderConfig; diagnosis?: ReactNode }) => (
    <div>
      表单主体:{p.draft.display_name}
      {p.diagnosis}
    </div>
  ),
}))
vi.mock('./DiagnosisPanel', () => ({
  DiagnosisPanel: () => <div>诊断面板</div>,
}))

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

type Props = Parameters<typeof ProviderEditor>[0]

function base(over: Partial<Props> = {}): Props {
  return {
    draft: prov(),
    isNew: false,
    dirty: false,
    saving: false,
    saveDisabled: false,
    actionError: '',
    pendingIntent: null,
    onPatch: vi.fn(),
    onSave: vi.fn(),
    onReset: vi.fn(),
    onCancel: vi.fn(),
    onDiscard: vi.fn(),
    onKeepEditing: vi.fn(),
    onDismissError: vi.fn(),
    ...over,
  }
}

describe('ProviderEditor 行内编辑面板', () => {
  it('新建与编辑的标题各按各的写，未保存时给出标记', () => {
    const { rerender } = render(<ProviderEditor {...base({ isNew: true, draft: prov({ display_name: '' }) })} />)
    expect(screen.getByText('新建 provider')).toBeTruthy()
    rerender(<ProviderEditor {...base({ dirty: true })} />)
    expect(screen.getByText('编辑 深度求索')).toBeTruthy()
    expect(screen.getByText('未保存')).toBeTruthy()
  })

  it('重置只在有未保存改动时出现，点了放弃草稿', async () => {
    const user = userEvent.setup()
    const onReset = vi.fn()
    const { rerender } = render(<ProviderEditor {...base({ dirty: true, onReset })} />)
    expect(screen.getByRole('button', { name: /重置/ }).getAttribute('title')).toContain('放弃草稿')
    await user.click(screen.getByRole('button', { name: /重置/ }))
    expect(onReset).toHaveBeenCalledOnce()
    // 不脏时没有重置钮
    rerender(<ProviderEditor {...base({ dirty: false })} />)
    expect(screen.queryByRole('button', { name: /重置/ })).not.toBeInTheDocument()
  })

  it('取消回到列表', async () => {
    const user = userEvent.setup()
    const onCancel = vi.fn()
    render(<ProviderEditor {...base({ onCancel })} />)
    await user.click(screen.getByRole('button', { name: '取消' }))
    expect(onCancel).toHaveBeenCalledOnce()
  })

  it('保存只在 dirty 且校验通过时可用；保存中写保存中…', async () => {
    const user = userEvent.setup()
    const onSave = vi.fn()
    const { rerender } = render(<ProviderEditor {...base({ onSave })} />)
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(true)
    rerender(<ProviderEditor {...base({ onSave, dirty: true })} />)
    await user.click(screen.getByRole('button', { name: '保存' }))
    expect(onSave).toHaveBeenCalledOnce()
    rerender(<ProviderEditor {...base({ dirty: true, saveDisabled: true })} />)
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(true)
    rerender(<ProviderEditor {...base({ dirty: true, saving: true })} />)
    expect((screen.getByRole('button', { name: '保存中…' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('dirty 收起确认条：文案按意图区分，丢弃执行被拦的操作', async () => {
    const user = userEvent.setup()
    const onDiscard = vi.fn()
    const { rerender } = render(<ProviderEditor {...base({ pendingIntent: 'collapse', onDiscard })} />)
    expect(screen.getByText(/收起将丢弃这些更改/)).toBeTruthy()
    expect(screen.getByRole('button', { name: '丢弃并收起' })).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '丢弃并收起' }))
    expect(onDiscard).toHaveBeenCalledOnce()
    rerender(<ProviderEditor {...base({ pendingIntent: 'switch', onDiscard })} />)
    expect(screen.getByText(/切换到其他行将丢弃这些更改/)).toBeTruthy()
    expect(screen.getByRole('button', { name: '丢弃并切换' })).toBeTruthy()
  })

  it('确认条上选继续编辑不丢弃', async () => {
    const user = userEvent.setup()
    const onKeepEditing = vi.fn()
    render(<ProviderEditor {...base({ pendingIntent: 'collapse', onKeepEditing })} />)
    await user.click(screen.getByRole('button', { name: '继续编辑' }))
    expect(onKeepEditing).toHaveBeenCalledOnce()
    expect(screen.queryByRole('button', { name: '丢弃并收起' })).toBeTruthy()
  })

  it('保存失败回显错误文本，可关闭', async () => {
    const user = userEvent.setup()
    const onDismissError = vi.fn()
    render(<ProviderEditor {...base({ actionError: '服务返回 409：名称已被占用', onDismissError })} />)
    expect(screen.getByText('服务返回 409：名称已被占用')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '关闭错误提示' }))
    expect(onDismissError).toHaveBeenCalledOnce()
  })

  it('面板空白布局层带 data-editor-surface 标记（点别处收起按它判定）', () => {
    const { container } = render(<ProviderEditor {...base()} />)
    expect(container.querySelectorAll('[data-editor-surface]').length).toBe(3)
    expect(screen.getByText('表单主体:深度求索')).toBeTruthy()
    expect(screen.getByText('诊断面板')).toBeTruthy()
  })
})
