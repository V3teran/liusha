import { describe, expect, it } from 'vitest'
import {
  adoptionOutcomeColor,
  adoptionOutcomeLabel,
  corpusScopeLabel,
  corpusSourceColor,
  corpusSourceLabel,
  CORPUS_SORT_OPTIONS,
  CORPUS_SOURCE_OPTIONS,
} from './corpus'

describe('corpus 来源与展示', () => {
  it('corpusSourceLabel：已知来源给中文，未知原样返回', () => {
    expect(corpusSourceLabel('agent')).toBe('任务沉淀')
    expect(corpusSourceLabel('expert')).toBe('人工编写')
    expect(corpusSourceLabel('other')).toBe('other')
  })

  it('corpusSourceColor：未知来源落中性色', () => {
    expect(corpusSourceColor('agent')).toBe('var(--corpus-agent)')
    expect(corpusSourceColor('other')).toBe('var(--status-neutral)')
  })

  it('来源与排序下拉选项与词表一致', () => {
    expect(CORPUS_SOURCE_OPTIONS.map((o) => o.value)).toEqual(['agent', 'expert'])
    expect(CORPUS_SORT_OPTIONS.map((o) => o.value)).toEqual(['updated', 'failed'])
  })
})

describe('adoptionOutcomeLabel 采用回执读法', () => {
  it('outcome 已落定：有产出 / 失败或无产出（任务与动作状态不参与判定）', () => {
    expect(adoptionOutcomeLabel({ outcome: 'succeeded', task_status: 'completed', action_status: 'completed' })).toBe('有产出')
    expect(adoptionOutcomeLabel({ outcome: 'failed', task_status: 'aborted', action_status: 'failed' })).toBe('失败或无产出')
  })

  it('未落定：任务进行中是尚未结算，不能说它没有检验过', () => {
    expect(
      adoptionOutcomeLabel({ outcome: 'unresolved', task_status: 'active', action_status: 'completed' }),
    ).toBe('尚未结算')
  })

  it('未落定且没有任务/动作状态：状态未知（空串视同没有）', () => {
    expect(adoptionOutcomeLabel({ outcome: 'unresolved', task_status: '', action_status: '' })).toBe('状态未知')
  })

  it('回执晚于动作落定：被否决或中止的动作是未检验', () => {
    expect(
      adoptionOutcomeLabel({ outcome: 'unresolved', task_status: 'completed', action_status: 'rejected' }),
    ).toBe('未检验')
    expect(
      adoptionOutcomeLabel({ outcome: 'unresolved', task_status: 'aborted', action_status: 'aborted' }),
    ).toBe('未检验')
  })
})

describe('adoptionOutcomeColor 与 scopeLabel', () => {
  it('outcome 颜色：成功绿、失败红、未落定不着色', () => {
    expect(adoptionOutcomeColor('succeeded')).toBe('text-status-success')
    expect(adoptionOutcomeColor('failed')).toBe('text-status-error')
    expect(adoptionOutcomeColor('unresolved')).toBeUndefined()
  })

  it('corpusScopeLabel：null 通用、场景名优先、删除标注', () => {
    expect(corpusScopeLabel(null)).toBe('通用')
    expect(corpusScopeLabel({ code: 'ctf', name: 'CTF', deleted: false })).toBe('CTF')
    expect(corpusScopeLabel({ code: 'ctf', name: '', deleted: false })).toBe('ctf')
    expect(corpusScopeLabel({ code: 'old', name: '旧场景', deleted: true })).toBe('old（场景已删除）')
  })
})
