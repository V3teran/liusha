import type { ApprovalRequester, Operation, RuleMatch, RuleTrigger } from '@/api/governance'

// 审批规则、被拦下的一方与要做的操作的读法：规则页的列表与编辑器、审批面板、探索图的悬停说明
// 共用。触发条件的写法与后端 approval.Trigger.Describe 同一口径——审批原因（reason）里引用的就是
// 这一句，两边读起来一样。

/** 被拦下的一方（执行者与评估者拦法一样：停在要做的那次调用之前）。 */
export const REQUESTER_LABEL: Record<ApprovalRequester, string> = { executor: '执行者', evaluator: '评估者' }

export const MATCH_LABEL: Record<RuleMatch, string> = { is: '是', contains: '包含', regex: '匹配正则' }

/** 会作用到外部的工具做的是什么事（选择框里跟在工具名后面，给不熟悉工具名的人看）。 */
const TOOL_HINT: Record<string, string> = {
  http_request: '发请求',
  command_run: '跑命令',
  browser_drive: '开浏览器',
  web_fetch: '抓网页',
}

/** 工具在选择框里的写法：「command_run（跑命令）」；不认识的工具只写名字。 */
export function toolOptionLabel(tool: string): string {
  return TOOL_HINT[tool] ? `${tool}（${TOOL_HINT[tool]}）` : tool
}

/** 一条触发条件读成一句：「command_run 的 command 匹配正则 a 或 b，且 …」。 */
export function describeTrigger(t: RuleTrigger): string {
  const tool = t.tool || '任意工具'
  const conds = t.conditions ?? []
  if (conds.length === 0) return `${tool} 的每一次操作`
  const parts = conds.map((c) => `${c.field || '任意参数'} ${MATCH_LABEL[c.match] ?? c.match} ${c.values.join(' 或 ')}`)
  return `${tool} 的 ${parts.join('，且 ')}`
}

/** 一条规则的全部触发条件读成一行：满足任意一条即拦。 */
export function describeTriggers(triggers: RuleTrigger[]): string {
  return triggers.map(describeTrigger).join('；或 ')
}

/** 操作的参数（有值的），按名字排序。 */
export function operationFields(op: Operation): [string, string][] {
  return Object.entries(op.fields ?? {})
    .filter(([, v]) => v !== '')
    .sort(([a], [b]) => a.localeCompare(b))
}

/** 操作读成一行（悬停说明这类纯文本处用）：「command_run（command：rm -rf /）」，过长的值截断。 */
export function operationLine(op: Operation, maxValue = 80): string {
  const fields = operationFields(op).map(([k, v]) => `${k}：${v.length > maxValue ? `${v.slice(0, maxValue)}…` : v}`)
  return fields.length > 0 ? `${op.tool}（${fields.join('，')}）` : op.tool
}
