import type { LucideIcon } from 'lucide-react'
import { Compass, Zap, Scale, Eye, Bot, FoldVertical, FlaskConical } from 'lucide-react'
import { catColor, catSoft, type CategoricalHue } from './categoricalColor'

// 智能体身份色引用分类色 token（见 categoricalColor.ts），深浅主题各自校准。

export interface AgentAccent {
  accent: string
  soft: string
}

export interface AgentProfile {
  accent: string
  soft: string
  icon: LucideIcon
  label: string
}

const FIXED: Record<string, AgentProfile> = {
  planner: {
    accent: catColor('violet'),
    soft: catSoft('violet'),
    // 罗盘=方向/战略，规划者的经典隐喻。
    icon: Compass,
    label: '规划'
  },
  executor: {
    accent: catColor('emerald'),
    soft: catSoft('emerald'),
    icon: Zap,
    label: '执行'
  },
  evaluator: {
    accent: catColor('sky'),
    soft: catSoft('sky'),
    icon: Scale,
    label: '评估'
  },
  monitor: {
    accent: catColor('pink'),
    soft: catSoft('pink'),
    icon: Eye,
    label: '监察'
  },
  // 助手：会话里的问答身份。意图分类与会话标题这两个调用也记在它名下。
  assistant: {
    accent: catColor('neutral'),
    soft: catSoft('neutral'),
    icon: Bot,
    label: '助手'
  },
  // 上下文压缩与经验沉淀是调用角色，不是工作群里的智能体。键是后端写进模型
  // 调用的角色名（CallMeta.Role），两边的拼写必须一致——对不上时页面上就会显示英文原样。
  compaction: {
    accent: catColor('orange'),
    soft: catSoft('orange'),
    icon: FoldVertical,
    label: '压缩'
  },
  // 经验沉淀：从任务记录中提炼可复用的知识。
  distill: {
    accent: catColor('lime'),
    soft: catSoft('lime'),
    icon: FlaskConical,
    label: '提炼'
  },
}

/** 登记过的身份，顺序即它们在名单类界面里的排列顺序（认知循环的四个 agent 在前）。 */
export const KNOWN_CALL_ROLES: readonly string[] = Object.keys(FIXED)

/** 未登记的调用方排在最后，同一名次保留原来的顺序。 */
export function callRoleRank(role: string): number {
  const i = KNOWN_CALL_ROLES.indexOf(role)
  return i === -1 ? KNOWN_CALL_ROLES.length : i
}

const FALLBACK_PALETTE: CategoricalHue[] = ['pink', 'cyan', 'lime', 'orange', 'violet']

function hashIndex(s: string, mod: number): number {
  let h = 0
  for (let i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) >>> 0
  return h % mod
}

export function agentProfile(name?: string): AgentProfile {
  const n = name?.trim()
  if (!n) return { accent: catColor('neutral'), soft: catSoft('neutral'), icon: Bot, label: '' }
  if (FIXED[n]) return FIXED[n]
  const hue = FALLBACK_PALETTE[hashIndex(n, FALLBACK_PALETTE.length)]
  return { accent: catColor(hue), soft: catSoft(hue), icon: Bot, label: n }
}

export function agentAccent(name?: string): AgentAccent {
  const profile = agentProfile(name)
  return { accent: profile.accent, soft: profile.soft }
}

export function agentLabel(name?: string): string {
  return agentProfile(name).label
}
