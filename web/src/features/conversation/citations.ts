import type { Message } from '@/api/types'
import { agentLabel } from '@/lib/agentColor'
import { authorOf } from './threadRows'

/**
 * 一条可被引用的消息的作者显示名：智能体与助手按名册里的显示名，人的消息按账号名（自己发的写「你」）。
 * 身份只取消息上系统记下的那一栏，不从正文猜。
 */
export function authorLabel(msg: Message, names: ReadonlyMap<string, string>, username: string): string {
  const code = authorOf(msg)
  if (code) return names.get(code) || agentLabel(code)
  const actor = msg.metadata?.actor
  return !actor ? '未知作者' : actor === username ? '你' : actor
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
