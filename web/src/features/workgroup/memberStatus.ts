import type { Message } from '@/api/types'
import { laneAuthor } from '@/stores/conversation'
import { dayKey, dayLabel } from '@/lib/format'
import { buildThreadRows, inFlightToolCalls } from '@/features/conversation/threadRows'

/**
 * 成员状态是软件状态，不是在线状态：不说「在线 / 离线」，也不凭最后一条消息里写着「正在工作」
 * 就一直显示工作中。每个状态都有可核实的依据，取不到依据时如实写「状态未知」。
 */
export type MemberStatus = 'idle' | 'working' | 'awaiting_approval' | 'paused' | 'ended' | 'unknown'

export const MEMBER_STATUS_LABEL: Record<MemberStatus, string> = {
  idle: '待命',
  working: '工作中',
  awaiting_approval: '等待审批',
  paused: '已暂停',
  ended: '已结束',
  unknown: '状态未知',
}

/** 所属任务此刻的处境：进行中（含排队与停驻）、暂停中、已结束；读不到时不知道。 */
export type TaskSituation = 'running' | 'paused' | 'ended' | 'unknown'

export interface MemberActivity {
  task: TaskSituation
  /** 有在途工作的智能体：还没出终稿的轮、执行中的工具调用、正在输出的那一道 */
  working: ReadonlySet<string>
  /** 有审批在等人决定的智能体 */
  awaiting: ReadonlySet<string>
  /** 助手正在回答 */
  answering: boolean
}

// 状态的先后即优先级：任务结束、暂停对全体成员成立，排在最前；等待审批比工作中具体（审批一落定
// 才接着做）；任务在进行中而手上没有在途的工作才是待命；连任务处境都不知道时不猜。
export function memberStatus(code: string, a: MemberActivity): MemberStatus {
  if (code === 'assistant') return a.answering ? 'working' : 'idle'
  switch (a.task) {
    case 'ended':
      return 'ended'
    case 'paused':
      return 'paused'
    case 'running':
      if (a.awaiting.has(code)) return 'awaiting_approval'
      return a.working.has(code) ? 'working' : 'idle'
    default:
      return 'unknown'
  }
}

/** 时间线上此刻有在途工作的智能体（MemberActivity.working 的依据）。 */
export function agentsAtWork(messages: Message[], live: readonly string[]): Set<string> {
  const atWork = new Set<string>()
  for (const row of buildThreadRows(messages, { dayKey, dayLabel })) {
    if (row.kind === 'round') atWork.add(row.agent)
  }
  const running = inFlightToolCalls(messages)
  for (const m of messages) {
    if (running.has(m.seq)) atWork.add(m.metadata?.agent_name ?? '')
  }
  for (const key of live) atWork.add(laneAuthor(key))
  return atWork
}
