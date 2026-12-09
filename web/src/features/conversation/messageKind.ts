import type { Message } from '@/api/types'

// 会话卡片分类——单一真相源，TimelineThread（agent 卡渲染分发）与 threadRows（按步分组折叠）共用，避免逻辑分叉。
// 事件面（后端写者）：reasoning（agent 每轮终稿）、task_status（任务生命周期节点）、
// steering（运行中引导的回执）、
// step（一步推理：模型想了什么，随后为此调了哪些工具）、tool_call/tool_result（工具过程事件，执行前后各一条）、
// finding（坐实发现：晋升 result 的主张经 ClaimSink 落库即发，中性领域词）、
// approval（审批卡片：执行者或评估者要做的调用比中审批规则，系统停在它之前问人；卡片按审批 ID 现取状态）。
export type MessageKindTag =
  | 'user'
  | 'assistant'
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
  if (!ev) return 'assistant'
  if (ev.kind === 'reasoning') return 'reasoning'
  if (ev.kind === 'step') return 'step'
  if (ev.kind === 'task_status') return 'task-status'
  if (ev.kind === 'steering') return 'steering'
  if (ev.kind === 'finding') return 'finding'
  if (ev.kind === 'approval') return 'approval'
  if (ev.kind === 'tool_call') return 'tool-call'
  if (ev.kind === 'tool_result') return 'tool-result'
  return 'assistant'
}

// 一轮的过程（每一步的思考与它调起的工具）——归进所属那一轮的卡里；其余（终稿/状态/会话）独立成行。
export function isRoundProcess(tag: MessageKindTag): boolean {
  return tag === 'step' || tag === 'tool-call' || tag === 'tool-result'
}
