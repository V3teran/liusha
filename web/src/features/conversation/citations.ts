import type { Message } from '@/api/types'
import { agentLabel } from '@/lib/agentColor'
import { authorOf } from './threadRows'
import { classifyMessage } from './messageKind'

/**
 * 一条可被引用的消息的作者显示名。身份只取消息上系统记下的那一栏，不从正文猜：
 * - 人发的（指令、提问、公开讨论）按消息上记下的账号，自己发的写「你」。升级前落下的消息没有记账号：
 *   写「未知作者」，不按当前登录人认领——它未必是这个人发的；
 * - 工作成员与助手留下的（一轮的结论、坐实的发现、群里的发言，连同它们的过程事件）按名册里的显示名，
 *   作者记在 agent_name 里；
 * - 其余是系统落下的记录（任务状态、引导的回执、审批、公告与提示），不属于任何成员：写「系统」。
 * 助手拿到的公开记录里作者也是这么分的（后端 dispatch 的 Record），出处链接上的名字才对得上它写的那句话。
 */
export function authorLabel(msg: Message, names: ReadonlyMap<string, string>, username: string): string {
  const tag = classifyMessage(msg)
  if (tag === 'user' || tag === 'discussion') {
    const actor = msg.metadata?.actor
    return !actor ? '未知作者' : actor === username ? '你' : actor
  }
  // 过程事件（一步的思考、工具调用与结果）不在 authorOf 的名单里——筛选与配色按整轮归属；署名要认得出是谁的
  const process = tag === 'step' || tag === 'tool-call' || tag === 'tool-result'
  const code = authorOf(msg) || (process ? msg.metadata?.agent_name || '' : '')
  if (code) return names.get(code) || agentLabel(code)
  // 该有作者却没记下的（成员的记录缺 agent_name）是查不到；系统落下的记录本来就没有作者
  return tag === 'reasoning' || tag === 'finding' || tag === 'speech' || process ? '未知作者' : '系统'
}

// 助手标注出处的写法：句末的 〔#序号〕（序号是它在公开记录里看到的消息序号）。
const CITATION = /〔#(\d+)〕/g

/**
 * 把助手回答里的出处标注换成指向原消息的链接，链接文字是原消息的作者。认不出的序号（原消息已不在
 * 这个会话里）原样留着，不编一个出处。产出的是 markdown 链接，交给 Markdown 渲染；href 以 # 开头，
 * 由 onFollow 接管定位。
 */
export function linkCitations(text: string, lookup: (seq: number) => string | undefined): string {
  return text.replace(CITATION, (whole, digits: string) => {
    const author = lookup(Number(digits))
    if (author === undefined) return whole
    // 方括号在 markdown 里有结构含义，成员名里若带就换成全角
    const label = author.replace(/\[/g, '［').replace(/]/g, '］')
    return `[［${label}］](#msg-${digits} '定位到出处')`
  })
}

/** 消息在时间线上的站内锚点（linkCitations 生成的 href）。 */
export function messageAnchor(seq: number): string {
  return `#msg-${seq}`
}

export function isMessageAnchor(href: string): boolean {
  return /^#msg-\d+$/.test(href)
}

export function anchorSeq(href: string): number {
  return Number(href.slice('#msg-'.length))
}
