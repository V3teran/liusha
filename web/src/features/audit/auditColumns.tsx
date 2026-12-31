import { createColumnHelper } from '@tanstack/react-table'
import type { AuditEvent } from '@/api/audit'
import { cn } from '@/lib/utils'
import { clockTime, dateOnly, fullTime } from '@/lib/format'

const columnHelper = createColumnHelper<AuditEvent>()

/** 表格 meta：# 列页内序号 = startIndex + 行号 + 1。 */
export interface AuditTableMeta {
  readonly startIndex: number
}

// 操作的中文名单点定义（「动作」在探索图里专指智能体的动作节点，这里一律叫操作）（与后端 audit 包词表一一对应；未登记的代码原样展示不丢信息）。
const ACTION_LABEL: Record<string, string> = {
  'auth.login': '登录',
  'auth.login_failed': '登录失败',
  'auth.logout': '退出',
  'auth.password_change': '修改密码',
  'task.create': '创建任务',
  'task.pause': '暂停任务',
  'task.resume': '继续任务',
  'task.stop': '停止任务',
  'task.goal_change': '调整目标',
  'task.goal_append': '追加要求',
  'task.action_assign': '指派动作',
  'task.action_reject': '否决动作',
  'schedule.set': '保存定时模板',
  'schedule.delete': '删除定时模板',
  'conversation.announcement_set': '发布或修改群公告',
  'conversation.announcement_delete': '删除群公告',
  'conversation.assistant_model_set': '调整助手模型或思考深度',
  'conversation.delete': '删除会话',
  'credential.set': '写入凭证',
  'credential.delete': '删除凭证',
  'approval.approve': '批准审批',
  'approval.reject': '驳回审批',
  'approval_rule.set': '保存审批规则',
  'approval_rule.delete': '删除审批规则',
  'approval_rule.restore': '恢复内置规则',
  'constraint.set': '保存通用约束',
  'constraint.delete': '删除通用约束',
  'batch_constraint.set': '修改批次约束',
  'provider.set': '保存对话模型',
  'provider.delete': '删除对话模型',
  'model_pool.set': '保存模型池',
  'model_pool.clear': '清空模型池',
  'retrieval_model.set': '保存检索模型',
  'retrieval_model.key_clear': '清除检索密钥',
  'search_service.set': '保存搜索服务',
  'search_service.delete': '删除搜索服务',
  'search_service.reorder': '调整搜索顺序',
  'agent.set': '保存智能体配置',
  'agent.reset': '智能体恢复出厂',
  'scenario.set': '保存场景',
  'scenario.delete': '删除场景',
  'scenario.reset': '场景恢复出厂',
  'scenario.restore': '恢复内置场景',
  'skill.set': '保存技能',
  'skill.delete': '删除技能',
  'skill.reset': '技能恢复出厂',
  'skill.restore': '恢复内置技能',
  'skill.assign': '调整技能装配',
  'tool.assign': '调整工具装配',
  'settings.set': '保存系统设置',
  'settings.reset': '设置恢复出厂',
  'finding.set': '处置发现',
  'corpus.set': '保存知识条目',
  'corpus.delete': '删除知识条目',
  'corpus.import': '导入知识库',
  'workspace_file.create': '新建工作空间文件',
  'workspace_file.set': '写入工作空间文件',
  'workspace_file.delete': '删除工作空间文件',
  'workspace_dir.create': '新建工作空间目录',
}

/** 目标类型中文文案。 */
const TARGET_LABEL: Record<string, string> = {
  auth: '账号',
  task: '任务',
  schedule: '定时模板',
  conversation: '会话',
  credential: '凭证',
  approval: '审批',
  approval_rule: '审批规则',
  constraint: '通用约束',
  assignment: '批次',
  provider: '对话模型',
  model_pool: '模型池',
  retrieval_model: '检索模型',
  search_service: '搜索服务',
  workspace_file: '工作空间文件',
  workspace_dir: '工作空间目录',
  agent: '智能体',
  scenario: '场景',
  skill: '技能',
  tool: '工具',
  settings: '系统设置',
  finding: '发现',
  corpus: '知识库',
}

export function actionLabel(action: string): string {
  return ACTION_LABEL[action] ?? action
}

export function targetLabel(kind: string): string {
  return TARGET_LABEL[kind] ?? kind
}

/** UUID 的写法（不带首尾锚点：别处要把它拼进更长的规则里）。 */
const UUID_PATTERN = '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}'

const UUID = new RegExp(`^${UUID_PATTERN}$`, 'i')

/** 工作空间里任务目录下的路径：<批次编号>/<任务编号>/… */
const PATH_UNDER_TASK = new RegExp(`^${UUID_PATTERN}/${UUID_PATTERN}/(.+)$`, 'i')

/**
 * 目标列一行放得下的字符数：等宽小字号一个字符 7.2px（页面上量的），目标列按设计宽度 220px、去掉左右
 * 内边距各 16px 是 188px，放得下 26 个。
 */
const TARGET_MAX_CHARS = 26

/** 对一组资源整体做的操作在审计里的目标编号（与后端同一处约定）。 */
const TARGET_ALL = 'all'

/** 工作空间的路径：文件与目录同一个写法。 */
const WORKSPACE_KINDS = new Set(['workspace_file', 'workspace_dir'])

/** 在产品里有永久编号的两类目标：审批规则（H1）、通用约束（C1）。 */
const CODED_KINDS = new Set(['approval_rule', 'constraint'])

/** 永久编号的写法：一个大写字母加序号。 */
const PERMANENT_CODE = /^[A-Z]\d+$/

/** 目标的永久编号（审批规则、通用约束记在详情的 code 里）；这类目标没记编号的（旧事件）返回空串。 */
function permanentCode(kind: string, meta?: Record<string, unknown> | null): string {
  const code = meta?.code
  return CODED_KINDS.has(kind) && typeof code === 'string' && PERMANENT_CODE.test(code) ? code : ''
}

/**
 * 目标在行内显示的那一种写法，完整的那个靠悬停。工作空间的路径开头是批次、任务两个编号（连斜杠 74 个字符），
 * 照原样显示时每一行都是同一个前缀，读不出删的是哪个文件：任务目录下的只显示任务目录下的部分（批次与
 * 任务的显示名在详情里），其余放不下的留结尾。对一组资源整体做的操作（导入知识库、调整搜索顺序）没有
 * 单独的一个可指，编号记 all，行内写「全部」。审批规则、通用约束在产品里叫 H1、C1，行内就显示这个，
 * 内部编号认不出是哪一条。别的目标的编号原样显示。
 */
export function targetDisplay(kind: string, id: string, meta?: Record<string, unknown> | null): string {
  if (id === TARGET_ALL) return '全部'
  const code = permanentCode(kind, meta)
  if (code) return code
  if (!WORKSPACE_KINDS.has(kind)) return id
	const underTask = PATH_UNDER_TASK.exec(id)
	const shown = underTask ? `…/${underTask[1]}` : id
	return shown.length > TARGET_MAX_CHARS ? `…${shown.slice(-(TARGET_MAX_CHARS - 1))}` : shown
}

/** 行内详情里排在最前的键：标题、名称、摘要、批次与任务、目标、追加的要求、理由、指令、批注、正文、批次约束。 */
const DETAIL_LEAD_KEYS = ['title', 'name', 'summary', 'batch', 'task', 'goal_preview', 'requirement_preview', 'reason', 'instruction', 'note', 'body', 'constraints']

/** 去掉对象里值是编号的项，嵌套的对象（如模型池的成员）同样处理；数组保留每个元素，只处理其中是对象的。 */
function withoutIDs(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(withoutIDs)
  if (value !== null && typeof value === 'object') {
    return Object.fromEntries(
      Object.entries(value as Record<string, unknown>)
        .filter(([, v]) => !(typeof v === 'string' && UUID.test(v)))
        .map(([k, v]) => [k, withoutIDs(v)]),
    )
  }
  return value
}

/** 一个值在行内的写法：文字不加引号（空的写成 ""），名单逐项列出，其余照 JSON。 */
function brief(value: unknown): string {
  if (value === null) return 'null'
  if (typeof value === 'string') return value === '' ? '""' : value
  if (Array.isArray(value)) return `[${value.map(brief).join(', ')}]`
  if (typeof value === 'object') return JSON.stringify(value)
  return String(value)
}

/** 「改了哪些字段」在行内的写法：字段: 之前 → 之后，各字段用分号隔开（悬停仍给完整的 JSON）。 */
export function changesText(changes: Record<string, { from?: unknown; to?: unknown }>): string {
  return Object.entries(changes)
    .map(([field, change]) => `${field}: ${brief(change?.from)} → ${brief(change?.to)}`)
    .join('; ')
}

/** 搜索服务的新顺序在行内的写法：协议依次列出（地址在悬停的完整内容里）。 */
function orderText(order: unknown[]): string {
  const protocolOf = (item: unknown) =>
    item !== null && typeof item === 'object' ? (item as { protocol?: unknown }).protocol : item
  return order.map((item) => String(protocolOf(item))).join(' → ')
}

/**
 * 详情在行内显示的那一份：去掉值是编号的项，人写的文字排在最前，其余键照原来的次序跟在后面；悬停仍给完整 JSON。
 * 目标的编号已经在「目标」列，其余编号（被否决的动作、创建时排下的运行、模型池成员指向的对话模型）行内读了也认不出是谁。
 * 文字也要排到前面：后端按键的字母序输出，模板的标题排在任务数、节奏、开关之后，一行里恰好读不到是哪个模板。
 * 「改了哪些字段」与搜索服务的新顺序照 JSON 写读起来是一串嵌套，改写成一句话（max_iterations: 50 → 200）。
 * omit 是不再在行内重复的键（目标的永久编号已经在「目标」列）；悬停仍给完整 JSON。
 */
export function inlineDetail(meta: Record<string, unknown>, omit: readonly string[] = []): string {
  const kept = (Object.entries(meta) as [string, unknown][])
    .filter(([k, v]) => !omit.includes(k) && !(typeof v === 'string' && UUID.test(v)))
    .map(([k, v]): [string, unknown] => {
      if (k === 'changes' && v !== null && typeof v === 'object' && !Array.isArray(v)) {
        return [k, changesText(v as Record<string, { from?: unknown; to?: unknown }>)]
      }
      if (k === 'order' && Array.isArray(v)) return [k, orderText(v)]
      return [k, v]
    })
  const rank = ([k]: [string, unknown]) => {
    const i = DETAIL_LEAD_KEYS.indexOf(k)
    return i === -1 ? DETAIL_LEAD_KEYS.length : i
  }
  kept.sort((a, b) => rank(a) - rank(b))
  return JSON.stringify(withoutIDs(Object.fromEntries(kept)))
}

/**
 * 列定义单点声明列宽。列顺序（审计流水读法：时间→谁→做了什么→对谁→附注）：
 * # → 时间 → 操作者 → 操作 → 目标 → 详情。
 * metadata 就地展示（量小、无需抽屉钻取），行内不显示编号（见 inlineDetail）；无附注时显示 —。
 */
export function buildAuditColumns() {
  return [
    columnHelper.display({
      id: 'seq',
      header: '#',
      size: 48,
      meta: { align: 'right' },
      cell: (ctx) => (
        <span className="block text-xs tabular-nums text-text-tertiary">
          {(ctx.table.options.meta as AuditTableMeta).startIndex + ctx.row.index + 1}
        </span>
      ),
    }),
    columnHelper.accessor('created_at', {
      header: '时间',
      size: 104,
      cell: (ctx) => {
        const iso = ctx.getValue()
        return (
          <span className="flex flex-col gap-px whitespace-nowrap text-xs tabular-nums text-text" title={fullTime(iso)}>
            <span>{dateOnly(iso) || '—'}</span>
            <span className="block text-xs text-text-tertiary">{clockTime(iso)}</span>
          </span>
        )
      },
    }),
    columnHelper.accessor('actor', {
      header: '操作者',
      size: 140,
      cell: (ctx) => <span className="block truncate font-mono text-xs text-text" title={ctx.getValue()}>{ctx.getValue()}</span>,
    }),
    columnHelper.accessor('action', {
      header: '操作',
      // 最长的操作名是八个字（「删除工作空间文件」），小字号一字 12px，连同单元格左右各 16px 的内边距
      size: 128,
      cell: (ctx) => (
        <span
          className={cn(
            'text-xs font-semibold',
            ctx.getValue() === 'auth.login_failed' ? 'text-status-warning' : 'text-text-secondary',
          )}
        >
          {actionLabel(ctx.getValue())}
        </span>
      ),
    }),
    columnHelper.accessor('target_kind', {
      header: '目标',
      size: 220,
      cell: (ctx) => {
        const e = ctx.row.original
        return (
          <span className="flex min-w-0 flex-col">
            <span className="text-xs text-text-secondary">{targetLabel(e.target_kind)}</span>
            <span className="truncate font-mono text-xs text-text-tertiary" title={e.target_id}>
              {targetDisplay(e.target_kind, e.target_id, e.metadata)}
            </span>
          </span>
        )
      },
    }),
    columnHelper.display({
      id: 'metadata',
      header: '详情',
      size: 260,
      cell: (ctx) => {
        const e = ctx.row.original
        const meta = e.metadata
        if (!meta || Object.keys(meta).length === 0) {
          return <span className="text-xs text-text-tertiary">—</span>
        }
        const text = JSON.stringify(meta)
        // 目标的永久编号已经在「目标」列，行内不再重复
        const inline = inlineDetail(meta, permanentCode(e.target_kind, meta) ? ['code'] : [])
        // 附注只有编号时行内与无附注同样写 —，悬停仍给完整内容
        return (
          <span className="block truncate font-mono text-xs text-text-tertiary" title={text}>
            {inline === '{}' ? '—' : inline}
          </span>
        )
      },
    }),
  ]
}
