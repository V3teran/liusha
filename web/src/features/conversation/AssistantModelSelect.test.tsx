import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { AssistantModelSelect, AnswerModelChip } from './AssistantModelSelect'
import { useAssistantModels } from './useAssistantModels'
import type { AssistantChoice } from '@/api/types'

vi.mock('./useAssistantModels', async (importOriginal) => ({
  ...(await importOriginal<typeof import('./useAssistantModels')>()),
  useAssistantModels: vi.fn(),
}))

const model = (code: string, name: string) => ({ code, name, model: `${code}-m`, reasoning_effort: 'low' as const })

describe('AssistantModelSelect 给助手选模型', () => {
  const noChoice: AssistantChoice = { assistant_model: '', assistant_reasoning_effort: '' }

  it('清单没取到（还在取）不渲染', () => {
    vi.mocked(useAssistantModels).mockReturnValue({ data: undefined } as never)
    const { container } = render(<AssistantModelSelect value={noChoice} onChange={vi.fn()} />)
    expect(container).toBeEmptyDOMElement()
  })

  it('助手没配模型且没有可选的行时不渲染两个下拉', () => {
    vi.mocked(useAssistantModels).mockReturnValue({ data: { models: [], defaults: [] } } as never)
    const { container } = render(<AssistantModelSelect value={noChoice} onChange={vi.fn()} />)
    expect(container).toBeEmptyDOMElement()
  })

  it('模型下拉：跟随缺省写明缺省是谁；每个可用行一项；选择交回回调', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    vi.mocked(useAssistantModels).mockReturnValue({
      data: { models: [model('glm', 'GLM 5.3 Flash'), model('ds', 'DeepSeek V4')], defaults: [{ ...model('glm', 'GLM 5.3 Flash'), enabled: true }] },
    } as never)
    render(<AssistantModelSelect value={noChoice} onChange={onChange} />)

    const select = screen.getByLabelText('助手的模型')
    expect((select as HTMLSelectElement).value).toBe('')
    expect(screen.getByRole('option', { name: '跟随缺省（GLM 5.3 Flash）' })).toBeInTheDocument()

    await user.selectOptions(select, 'ds')
    expect(onChange).toHaveBeenCalledWith({ ...noChoice, assistant_model: 'ds' })
  })

  it('所选模型已不可用：照它列出并写明，选它的人看得到要换', () => {
    vi.mocked(useAssistantModels).mockReturnValue({
      data: { models: [model('glm', 'GLM 5.3 Flash')], defaults: [] },
    } as never)
    render(<AssistantModelSelect value={{ ...noChoice, assistant_model: 'gone' }} onChange={vi.fn()} />)
    const options = (screen.getByLabelText('助手的模型') as HTMLSelectElement).options
    expect(options.length).toBe(3)
    expect(options[1].textContent).toBe('所选的模型（已不可用）')
  })

  it('思考深度下拉列出各档；保存中两个下拉都禁用', () => {
    const onChange = vi.fn()
    vi.mocked(useAssistantModels).mockReturnValue({
      data: { models: [model('glm', 'GLM 5.3 Flash')], defaults: [] },
    } as never)
    render(<AssistantModelSelect value={noChoice} onChange={onChange} saving />)

    const modelSelect = screen.getByLabelText('助手的模型') as HTMLSelectElement
    const effortSelect = screen.getByLabelText('助手的思考深度') as HTMLSelectElement
    expect(modelSelect.disabled).toBe(true)
    expect(effortSelect.disabled).toBe(true)
    // 默认档之外还有各档（REASONING_EFFORT_OPTIONS 的内容在模型页维护，这里只认有档可选）
    expect(effortSelect.options.length).toBeGreaterThan(1)
  })
})

describe('AnswerModelChip 回答上的模型标签', () => {
  it('显示落回答那一刻记下的显示名', () => {
    render(<AnswerModelChip model={{ code: 'glm', id: 'glm-5.3-flash', name: 'GLM 5.3 Flash' }} />)
    expect(screen.getByText('GLM 5.3 Flash')).toBeInTheDocument()
  })

  it('行被删掉只剩模型名时显示模型名', () => {
    render(<AnswerModelChip model={{ code: 'gone', id: 'deepseek-v4' }} />)
    expect(screen.getByText('deepseek-v4')).toBeInTheDocument()
  })
})
