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
    ...over,
  }
}

describe('adoptionOutcomeLabel', () => {
  it('做成与没做成照结局写', () => {
    expect(adoptionOutcomeLabel(adoption({ outcome: 'succeeded', action_status: 'completed' }))).toBe('做成')
    expect(adoptionOutcomeLabel(adoption({ outcome: 'failed', action_status: 'failed' }))).toBe('没做成')
  })

  it('没有可判的结局：任务还在进行、动作还没了的是未了结', () => {
    for (const state of ['open', 'running', 'awaiting_approval']) {
      expect(adoptionOutcomeLabel(adoption({ action_status: state }))).toBe('未了结')
    }
  })

  it('动作已了结（被人否决）或任务已结束的没检验到这条知识', () => {
    expect(adoptionOutcomeLabel(adoption({ action_status: 'rejected' }))).toBe('没检验')
    expect(adoptionOutcomeLabel(adoption({ action_status: 'completed' }))).toBe('没检验')
    expect(adoptionOutcomeLabel(adoption({ action_status: 'running', task_status: 'completed' }))).toBe('没检验')
    expect(adoptionOutcomeLabel(adoption({ action_status: 'open', task_status: 'aborted' }))).toBe('没检验')
    // 动作已被删除：同样没有可判的结局
    expect(adoptionOutcomeLabel(adoption({ action_status: '', task_status: '' }))).toBe('没检验')
  })
})

describe('adoptionOutcomeColor', () => {
  it('做成绿、没做成红，没有可判的结局用说明文字的色', () => {
    expect(adoptionOutcomeColor('succeeded')).toBe('text-status-success')
    expect(adoptionOutcomeColor('failed')).toBe('text-status-error')
    expect(adoptionOutcomeColor('unresolved')).toBeUndefined()
  })
})
