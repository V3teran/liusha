// 知识条目的来源（corpus.source）→ 展示文案 / 色。单一真相源：列表、详情、检索测试、筛选下拉
// 全部从此取值。取值与 DB corpus_source_check 一致：agent 任务沉淀 / expert 人工编写（录入、导入，
// 或人工改写过的任务沉淀）。

import type { CorpusAdoption, CorpusScenarioRef, CorpusSort, CorpusSource } from '@/api/corpus'

const CORPUS_SOURCE_META: Record<CorpusSource, { label: string; color: string }> = {
  agent: { label: '任务沉淀', color: 'var(--corpus-agent)' },
  expert: { label: '人工编写', color: 'var(--corpus-expert)' },
}

export function corpusSourceLabel(source: string): string {
  return CORPUS_SOURCE_META[source as CorpusSource]?.label ?? source
}

export function corpusSourceColor(source: string): string {
  return CORPUS_SOURCE_META[source as CorpusSource]?.color ?? 'var(--status-neutral)'
}

export const CORPUS_SOURCE_OPTIONS: ReadonlyArray<{ value: CorpusSource; label: string }> = [
  { value: 'agent', label: CORPUS_SOURCE_META.agent.label },
  { value: 'expert', label: CORPUS_SOURCE_META.expert.label },
]

export const CORPUS_SORT_OPTIONS: ReadonlyArray<{ value: CorpusSort; label: string }> = [
  { value: 'updated', label: '最近更新' },
  { value: 'failed', label: '没做成最多' },
]

/** 还在做的动作（没有结局）：其余状态都已了结。 */
const ADOPTION_IN_FLIGHT = new Set(['open', 'running', 'awaiting_approval'])

/**
 * 一次采用的结局文案。做成 / 没做成是对知识的检验；unresolved 没有可判的结局——任务还在进行、
 * 动作还没了的是「未了结」（以后会落定），动作已了结或任务已结束的是「没检验」（被人否决、
 * 被收回后没再排上）。
 */
export function adoptionOutcomeLabel(a: Pick<CorpusAdoption, 'outcome' | 'task_status' | 'action_status'>): string {
  switch (a.outcome) {
    case 'succeeded':
      return '做成'
    case 'failed':
      return '没做成'
  }
  return a.task_status === 'active' && ADOPTION_IN_FLIGHT.has(a.action_status) ? '未了结' : '没检验'
}

/** 结局的色：做成绿、没做成红，没有可判的结局是说明文字（列表与详情同一种写法）。 */
export function adoptionOutcomeColor(outcome: CorpusAdoption['outcome']): string | undefined {
  if (outcome === 'succeeded') return 'text-status-success'
  if (outcome === 'failed') return 'text-status-error'
  return undefined
}

/** 适用范围的文案：null = 通用；场景已删除时标注。 */
export function corpusScopeLabel(scenario: CorpusScenarioRef | null): string {
  if (!scenario) return '通用'
  if (scenario.deleted) return `${scenario.code}（场景已删除）`
  return scenario.name || scenario.code
}
