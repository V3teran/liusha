import type { Message } from '@/api/types'

// 时间线卡片的分类——单一真相源，TimelineThread（卡渲染分发）与 threadRows（按步分组折叠、视图筛选）共用。
// 成员发言：user（人）、assistant（助手）、discussion（人的公开讨论）、speech（工作成员在群里的发言与求答）。
// 系统落下的记录（不属于任何成员）：task_status（任务生命周期）、steering（运行中引导的回执）、approval（审批卡：
// 执行者或评估者要做的调用比中审批规则，系统停在它之前问人；卡片按审批 ID 现取状态）、announcement（群公告
// 发布 / 更新 / 删除的通知）、notice（系统的提示：回答没能生成、要求没能写进任务、成员没能回应）。
// 工作记录：reasoning（一轮的终稿；带 reply_to 的是被点名之后的回应轮）、step（一步的思考）、tool_call /
// tool_result（工具过程事件）。只有 finding 是正式结果。认不出的归 unknown：不归到任何一个成员名下。
export type MessageKindTag =
  | 'user'
  | 'assistant'
  | 'discussion'
  | 'speech'
  | 'announcement'
  | 'notice'
  | 'unknown'
  | 'reasoning'
  | 'step'
  | 'task-status'
  | 'steering'
  | 'finding'
  | 'approval'
  | 'tool-call'
  | 'tool-result'

export function classifyMessage(m: Message): MessageKindTag {
  if (m.kind === 'message') return m.role === 'user' ? 'user' : 'assistant'
  const ev = m.metadata
  if (!ev) return 'unknown'
  if (ev.kind === 'discussion') return m.role === 'user' ? 'discussion' : 'speech'
  if (ev.kind === 'announcement') return 'announcement'
  if (ev.kind === 'notice') return 'notice'
  if (ev.kind === 'reasoning') return 'reasoning'
  if (ev.kind === 'step') return 'step'
  if (ev.kind === 'task_status') return 'task-status'
  if (ev.kind === 'steering') return 'steering'
  if (ev.kind === 'finding') return 'finding'
  if (ev.kind === 'approval') return 'approval'
  if (ev.kind === 'tool_call') return 'tool-call'
  if (ev.kind === 'tool_result') return 'tool-result'
  return 'unknown'
}

// 一轮的过程（每一步的思考与它调起的工具）——归进所属那一轮的卡里；其余（终稿/状态/会话）独立成行。
export function isRoundProcess(tag: MessageKindTag): boolean {
  return tag === 'step' || tag === 'tool-call' || tag === 'tool-result'
}

/** 被点名之后的回应轮：一个工作成员对群里某条消息的公开回应，不是在做事。 */
export function isRespondRound(m: Message): boolean {
  return classifyMessage(m) === 'reasoning' && !!m.metadata?.reply_to
}

/** 引用与话题沿用原记录的类别，不从正文或输出检查推断结果。 */
export function messageCategory(m: Message): string {
  switch (classifyMessage(m)) {
    case 'finding': return '正式结果'
    case 'reasoning': return isRespondRound(m) ? '回应' : '工作记录'
    case 'discussion': return '讨论'
    case 'speech': return m.metadata?.ask ? '求答' : '发言'
    case 'assistant': return '答复'
    case 'user': return '消息'
    case 'task-status': return '任务状态'
    default: return '系统记录'
  }
}

/** 只取公开正文或标题；撤回后不再从附件、元数据里取旧内容。 */
export function messagePreview(m: Message): string {
  if (m.metadata?.withdrawn === true) return '消息已撤回'
  switch (classifyMessage(m)) {
    case 'finding': return m.metadata?.summary || m.content
    case 'reasoning': return m.metadata?.text || m.content
    default: return m.content || m.metadata?.attachments?.[0]?.name || ''
  }
}
