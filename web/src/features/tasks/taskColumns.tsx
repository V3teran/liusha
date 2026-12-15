import { createColumnHelper } from '@tanstack/react-table'
import { Clock } from 'lucide-react'
import { Pause, Play, Square } from 'lucide-react'
import { TokenPair } from '@/components/TokenPair'
import type { TaskSummary } from '@/api/types'
import { SeverityTally } from '@/features/finding/SeverityCounts'
import { clockTime, dateOnly, fullTime } from '@/lib/format'
import { taskStatusMeta } from '@/lib/taskStatus'
import { sourceColor, sourceLabel } from '@/lib/source'
import { cn } from '@/lib/utils'

const columnHelper = createColumnHelper<TaskSummary>()

// 任务目标的单行指称（确认弹层、下拉选项）：省略号只在真截断时出现——短目标带「…」是误导。
// 缺省 24 字适合句中指称；下拉展开时有富余宽度，可放宽以保留区分度。
export function goalHead(goal: string, max = 24): string {
  return goal.length > max ? `${goal.slice(0, max)}…` : goal
}

// 任务表列定义。对齐只有一个声明点（lib/tableLayout 的 meta.align），表头与单元格同侧：
// 数值列（序号、进度）靠右，文本、时间、状态列靠左，操作列跟着它的按钮靠右。
// # 是页内序号（offset+index+1）——task id 是 uuid 不可直显，序号仅定位用。
// 目标列是主列：十列里它分到 246px，正文折两行再截，悬停给全文。
//
// 全表设计宽度合计 1122px：1440 视口（侧栏展开）内容区刚好完整放下全部列，不出横向滚动
// （上限见 lib/tableLayout 的 DESKTOP_TABLE_BUDGET，已扣除列表区常显的纵向滚动条）。
// 十一列时目标列只有 162px，列表里每一行读出来都是同一个前缀。省出宽度的三处：
//   - Token 与轮数原是两列（128 + 64），并成一列两行，让出 64px：轮数那列内容只有 29px，
//     却要占一列的内边距与表头；
//   - 状态 92 → 84、来源 108 → 96：1440 下实测状态分到 69 只需要 48、来源分到 85 带上时钟图标也只要 64。
// 其余列都贴着各自内容的最小宽度（时间 67、操作 54），再让也凑不出一行的宽度，所以不动。

function buildTaskColumns(
  offset: number,
  /** 控制动作统一上交宿主（TaskTable）：暂停/停止由宿主过确认弹层后执行。 */
  requestControl?: (task: TaskSummary, action: 'pause' | 'resume' | 'stop') => void,
) {
  return [
    columnHelper.display({
      id: 'seq',
      header: '#',
      size: 44,
      meta: { align: 'right' },
      cell: (ctx) => (
        <span className="block text-xs tabular-nums text-text-tertiary">{offset + ctx.row.index + 1}</span>
      ),
    }),
    columnHelper.accessor('status', {
      header: '状态',
      // 84：状态一行（色点 + 三个字）48px，叠在下面的「待批准 99」53px，加内边距 24px 放得下；原为 92
      size: 84,
      cell: (ctx) => {
        const s = ctx.getValue()
        const paused = ctx.row.original.paused
        const meta = taskStatusMeta(s, paused)
        // 运行中色点呼吸（文字恒定，保对比度）——与对话列表的状态点同一视觉语法；
        // 暂停中是 active 的子状态：静态色点，不呼吸。
        // 待批准与运行状态是两件事：有事等人批准时其余工作照常推进，只剩它们时运行才停驻，
        // 所以另起一行文字叠在状态下面，不替换状态
        const pending = s === 'active' ? ctx.row.original.pending_approvals : 0
        return (
          <span className="flex flex-col items-start gap-1">
            <span className="inline-flex items-center gap-1.5 text-xs" style={{ color: meta.color }}>
              <i
                aria-hidden
                className={cn('h-1.5 w-1.5 rounded-full', meta.key === 'active' && 'motion-safe:animate-pulse')}
                style={{ background: meta.color }}
              />
              {meta.label}
            </span>
            {pending > 0 && (
              <span className="text-xs text-status-warning">待批准 {pending}</span>
            )}
          </span>
        )
      },
    }),
    columnHelper.accessor('goal', {
      header: '目标',
      // 246：十列里的主列宽度（省出来的三处见上）。任务目标一句话起步，一行放不下，折两行再截，悬停给全文。
      // 这点宽度下第二行读得到网址后面的半句，各行不再只剩同一个前缀
      size: 246,
      cell: (ctx) => (
        <span className="line-clamp-2 wrap-anywhere text-sm text-text" title={ctx.getValue()}>
          {ctx.getValue()}
        </span>
      ),
    }),
    columnHelper.accessor('source', {
      header: '来源',
      // 96：4 字来源 48px，定时触发的行再多一个 12px 的时钟图标与 4px 间隔，加内边距 24px 放得下；原为 108
      size: 96,
      cell: (ctx) => (
        <span className="flex items-center gap-1">
          <span className="text-xs" style={{ color: sourceColor(ctx.getValue()) }}>
            {sourceLabel(ctx.getValue())}
          </span>
          {ctx.row.original.scheduled && (
            <Clock
              className="h-3 w-3 shrink-0 text-text-tertiary"
              aria-label="定时触发"
            >
              <title>{`定时触发 · ${ctx.row.original.cron || 'cron'}`}</title>
            </Clock>
          )}
        </span>
      ),
    }),
    columnHelper.accessor('assignment_title', {
      header: '批次',
      // 124：批内序号 + 批次名；批次名截断，悬停给全名
      size: 124,
      cell: (ctx) => {
        const t = ctx.row.original
        // 进度前置（扫到第几个一目了然），悬停给批次全名
        const title = t.assignment_title
        return (
          <span
            className="block truncate text-xs text-text-secondary"
            title={title}
          >
            <span className="tabular-nums text-text-tertiary">
              [{t.assignment_index}/{t.assignment_total}]
            </span>
            <span className="ml-1">{title}</span>
          </span>
        )
      },
    }),
    columnHelper.accessor('findings_by_severity', {
      header: '发现',
      // 128：五个数各留两位（「12/34/56/78/90」实测 90px）；数的顺序见悬停提示
      size: 128,
      meta: { headerTitle: '按严重程度：严重 / 高危 / 中危 / 低危 / 信息' },
      cell: (ctx) => <SeverityTally counts={ctx.getValue()} />,
    }),
    // 进度与用量并在一列、上下两行：轮数说的是做到哪了，Token 说的是花了多少，都是这件任务做了多少的度量
    columnHelper.display({
      id: 'progress',
      header: '进度',
      // 128：轮数那行很短（「999 轮」36px），宽度由 Token 那行定：实测「↑999.9M ↓999.9k」103px，
      // 加内边距 24px 放得下；两头都上十亿的「↑999.9M ↓999.9M」106px，多出的落在内边距里，不裁切
      size: 128,
      meta: {
        align: 'right',
        headerTitle: '上面一行是轮数：各智能体为这次指令交出结论的次数；下面一行是输入与输出的 Token',
      },
      cell: (ctx) => {
        const t = ctx.row.original
        return (
          <span className="flex flex-col items-end gap-px whitespace-nowrap">
            <span
              className="text-xs tabular-nums text-text-secondary"
              title={t.status === 'active' ? `已推理 ${t.round_count} 轮` : `共 ${t.round_count} 轮`}
            >
              {t.round_count} 轮
            </span>
            {/* TokenPair：与对话页、模型调用页同一呈现（↑入↓出，中性色——token 是度量数据不是风险信号，不借发现色板） */}
            {t.tokens_in || t.tokens_out ? (
              <TokenPair inTokens={t.tokens_in} outTokens={t.tokens_out} />
            ) : (
              <span className="text-xs text-text-tertiary">—</span>
            )}
          </span>
        )
      },
    }),
    columnHelper.accessor('created_at', {
      header: '创建时间',
      size: 96,
      cell: (ctx) => (
        <span className="flex flex-col gap-px whitespace-nowrap text-xs tabular-nums text-text" title={fullTime(ctx.getValue())}>
          <span>{dateOnly(ctx.getValue()) || '—'}</span>
          <span className="block text-xs text-text-tertiary">{clockTime(ctx.getValue())}</span>
        </span>
      ),
    }),
    columnHelper.accessor('ended_at', {
      header: '结束时间',
      size: 96,
      cell: (ctx) => {
        const iso = ctx.getValue()
        if (!iso) return <span className="block text-xs text-text-tertiary">—</span>
        return (
          <span className="flex flex-col gap-px whitespace-nowrap text-xs tabular-nums text-text" title={fullTime(iso)}>
            <span>{dateOnly(iso) || '—'}</span>
            <span className="block text-xs text-text-tertiary">{clockTime(iso)}</span>
          </span>
        )
      },
    }),
    // 操作列：进行中的行提供 暂停/继续（按 paused 单键切换）+ 停止；已结束的行留空——
    // 列宽固定，留空不会让布局跳动；不可用的控件留在每一行只会稀释可操作行的信号。
    // 为什么不能操作由详情面板（禁用态 + 说明）交代。暂停在服务端是 task.paused 的同步 CAS——
    // 响应返回即已生效，onOperated 刷新后按钮随之翻转，无需考虑事件延迟。
    columnHelper.display({
      id: 'actions',
      header: '操作',
      // 80：两个图标钮共 54px + 内边距 24px
      size: 80,
      // 表头跟着按钮靠右：靠左的「操作」两个字下面是一排贴着右缘的按钮，对不上
      meta: { align: 'right' },
      cell: (ctx) => {
        const t = ctx.row.original
        if (t.status !== 'active') return null
        const run = (action: 'pause' | 'resume' | 'stop') => {
          requestControl?.(t, action)
        }
        return (
          <span className="flex items-center justify-end gap-0.5" onClick={(e) => e.stopPropagation()}>
            {/* 暂停/继续合并为随 paused 翻转的单切换钮；停止独立（终态，走确认） */}
            <button
              type="button"
              aria-label={t.paused ? '继续任务' : '暂停任务'}
              title={t.paused ? '继续（从探索图进度恢复执行）' : '暂停（保留进度，可继续）'}
              onClick={() => run(t.paused ? 'resume' : 'pause')}
              className="rounded-md p-1.5 text-text-secondary transition-colors hover:bg-surface-2 hover:text-text"
            >
              {t.paused ? <Play className="h-3.5 w-3.5" /> : <Pause className="h-3.5 w-3.5" />}
            </button>
            <button
              type="button"
              aria-label="停止任务"
              title="停止（终态，可重新下发）"
              onClick={() => run('stop')}
              className="rounded-md p-1.5 text-text-secondary transition-colors hover:bg-status-error/10 hover:text-status-error"
            >
              <Square className="h-3.5 w-3.5" />
            </button>
          </span>
        )
      },
    }),
  ]
}

export { buildTaskColumns }
