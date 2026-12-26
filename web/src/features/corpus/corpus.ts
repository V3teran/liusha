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
  { value: 'failed', label: '失败或无产出的动作最多' },
]

/** 这里只描述动作，不能把产出归功于某一条知识。 */
export function adoptionOutcomeLabel(a: Pick<CorpusAdoption, 'outcome' | 'task_status' | 'action_status'>): string {
  switch (a.outcome) {
    case 'succeeded':
      return '有产出'
    case 'failed':
      return '失败或无产出'
  }
  if (!a.task_status || !a.action_status) return '状态未知'
  // 回执晚于动作落定。动作刚完成但尚未结算时，不能说它没有检验过。
  if (a.task_status === 'active') return '尚未结算'
  return a.action_status === 'rejected' || a.action_status === 'aborted' ? '未检验' : '状态未知'
}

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
