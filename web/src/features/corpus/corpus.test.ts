import { describe, expect, it } from 'vitest'
import type { CorpusAdoption } from '@/api/corpus'
import { adoptionOutcomeColor, adoptionOutcomeLabel } from './corpus'

function adoption(over: Partial<CorpusAdoption>): CorpusAdoption {
  return {
    task_id: 't1',
    task_goal: '',
    task_status: 'active',
    action_id: 'a1',
    action_status: 'running',
    instruction: '',
    outcome: 'unresolved',
    adopted_at: '',
    settled_at: null,
    citations: [],
    ...over,
  }
}

describe('adoptionOutcomeLabel', () => {
  it('有产出与失败或无产出照结局写', () => {
    expect(adoptionOutcomeLabel(adoption({ outcome: 'succeeded', action_status: 'completed' }))).toBe('有产出')
    expect(adoptionOutcomeLabel(adoption({ outcome: 'failed', action_status: 'failed' }))).toBe('失败或无产出')
  })

  it('没有可判的结局：任务还在进行、动作还没了的是尚未结算', () => {
    for (const state of ['open', 'running', 'awaiting_approval']) {
      expect(adoptionOutcomeLabel(adoption({ action_status: state }))).toBe('尚未结算')
    }
  })

  it('动作完成到落定回执之间不提前认定未检验；缺少状态不猜原因', () => {
    expect(adoptionOutcomeLabel(adoption({ action_status: 'completed' }))).toBe('尚未结算')
    expect(adoptionOutcomeLabel(adoption({ action_status: 'failed' }))).toBe('尚未结算')
    expect(adoptionOutcomeLabel(adoption({ action_status: 'rejected', task_status: 'completed' }))).toBe('未检验')
    expect(adoptionOutcomeLabel(adoption({ action_status: 'aborted', task_status: 'aborted' }))).toBe('未检验')
    expect(adoptionOutcomeLabel(adoption({ action_status: 'completed', task_status: 'completed' }))).toBe('状态未知')
    expect(adoptionOutcomeLabel(adoption({ action_status: '', task_status: '' }))).toBe('状态未知')
  })
})

describe('adoptionOutcomeColor', () => {
  it('有产出绿、失败或无产出红，没有可判的结局用说明文字的色', () => {
    expect(adoptionOutcomeColor('succeeded')).toBe('text-status-success')
    expect(adoptionOutcomeColor('failed')).toBe('text-status-error')
    expect(adoptionOutcomeColor('unresolved')).toBeUndefined()
  })
})
