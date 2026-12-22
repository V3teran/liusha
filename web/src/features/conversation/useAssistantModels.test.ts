import { describe, expect, it } from 'vitest'
import { assistantChoiceOf, defaultModelLabel, answerModelName, isDefaultChoice } from './useAssistantModels'

const row = (code: string, name: string) => ({ code, name, model: `${code}-model`, reasoning_effort: 'low' as const })

describe('给助手选的模型：说法与换算', () => {
  it('「跟随缺省」写明是谁来答，同档几个都列出；助手没配时照实说', () => {
    expect(defaultModelLabel([row('glm', 'GLM 5.3 Flash')])).toBe('跟随缺省（GLM 5.3 Flash）')
    expect(defaultModelLabel([row('glm', 'GLM 5.3 Flash'), row('ds', 'DeepSeek V4')])).toBe('跟随缺省（GLM 5.3 Flash / DeepSeek V4）')
    expect(defaultModelLabel([])).toBe('跟随缺省（助手还没配模型）')
  })

  it('一条回答的模型叫落回答时记下的显示名；没记下显示名就显示模型名', () => {
    expect(answerModelName({ code: 'glm', id: 'glm-5.3-flash', name: 'GLM 5.3 Flash' })).toBe('GLM 5.3 Flash')
    expect(answerModelName({ code: 'gone', id: 'deepseek-v4' })).toBe('deepseek-v4')
  })

  it('会话上没存的键按「没另选」补齐；模型与深度都没选才算跟随缺省', () => {
    expect(assistantChoiceOf({})).toEqual({ assistant_model: '', assistant_reasoning_effort: '' })
    expect(assistantChoiceOf({ assistant_model: 'glm' })).toEqual({ assistant_model: 'glm', assistant_reasoning_effort: '' })
    expect(assistantChoiceOf({ assistant_model: '', assistant_reasoning_effort: 'high' })).toEqual({ assistant_model: '', assistant_reasoning_effort: 'high' })
    expect(isDefaultChoice({ assistant_model: '', assistant_reasoning_effort: '' })).toBe(true)
    expect(isDefaultChoice({ assistant_model: '', assistant_reasoning_effort: 'high' })).toBe(false)
    expect(isDefaultChoice({ assistant_model: 'glm', assistant_reasoning_effort: '' })).toBe(false)
  })
})
