/**
 * 探索图节点卡片（唯一自定义节点，React Flow nodeTypes 注册名 'exploration'）。
 *
 * 固定 264×104（与 dagre 布局假设严格一致），全部缩放级别渲染同一结构。
 * kind 编码三层：全卡淡染底（远距离的面积色，打开即全图时的主识别通道）
 * → accent 图标（中距离）→ 中文标签（近处的精确语义）。
 * 文字一律中性 token：小号彩字在任何主题都难保 4.5:1。
 *
 * 点选节点后的三个状态由上层写进包装类（选中 / 来路上 / 无关），样式在 exploration.css；
 * 那里用到的类别色相经 CSS 变量 --exp-accent 取自这里。
 *
 * 线索的标记有四态（线索是事实观察带的高价值延伸说明：意外发现、有希望带来重大进展的方向）：
 * 待深挖（开着、没人认领）——四边橙色描边（.exp-card-lead）+ 右上角橙色脚印（LeadMark）；跟进
 * 中（被开跑中的动作认领）——脚印与描边换跟进连线的青色（LeadMarkActive / .exp-card-lead-
 * active）；已走过（关闭且曾被认领）——脚印与描边换灰色（LeadMarkWalked / .exp-card-lead-
 * walked，色取 --text-secondary）；没被认领就关闭——无任何标记，不值得走的东西不留脚印。脚印渲染在卡片外面：卡片
 * 裁切溢出内容，脚印要探出角上。描边与脚印的颜色由卡片写入的 --exp-lead 决定。关闭的类别与
 * 理由在详情面板。
 *
 * 审批的标记骑在同一个角上（ApprovalMark）：一只手掌，三种状态同一个图形、只换颜色——黄 =
 * 等人批准，绿 = 人已批准，红 = 人已驳回（APPROVAL_ACCENT）；卡片四边一条同色的粗虚线
 * （.exp-card-approval）。等人批准的那一枚无关节点退到背景时也不退。线索只落在事实观察上、
 * 审批只落在动作与假设上，两个标记不会同时出现。
 */

import { memo, type CSSProperties } from 'react'
import { Handle, Position, type NodeProps } from '@xyflow/react'
import { cn } from '@/lib/utils'
import {
  APPROVAL_ACCENT,
  approvalHint,
  approvalMark,
  kindProfile,
  leadHint,
  nodeChips,
  nodeTitle,
  LEAD_ACCENT,
  PURSUES_ACCENT,
} from '../kindTheme'
import type { ExplorationFlowNode } from '../layout'
import { LeadMarkActive, LeadMarkWalked, LeadMark } from '../LeadMark'
import { ApprovalMark } from '../ApprovalMark'

export const ExplorationNodeCard = memo(({ data }: NodeProps<ExplorationFlowNode>) => {
  const { node } = data
  const profile = kindProfile(node.kind)
  const Icon = profile.icon
  const title = nodeTitle(node) || '（无内容）'
  const chips = nodeChips(node)
  // 线索状态由画布按认领边推导（leadStatusOf）；单独渲染卡片时（测试）按开关退回待深挖 / 已关闭。
  // 已关闭且没被认领过的不留标记。
  const leadStatus = chips.lead ? (data.leadStatus ?? (chips.lead.closed ? 'closed' : 'idle')) : 'closed'
  const leadState = leadStatus === 'closed' ? 'none' : leadStatus
  const approval = approvalMark(node)
  const approvalTitle = approvalHint(node)
  // 右上角被角标占着（线索的脚印或审批的标记）：头部右侧给它让出位置
  const cornerMark = leadState !== 'none' || approval !== null

  return (
    <>
      <div
        className={cn(
          'exp-card group relative flex h-26 w-[264px] flex-col overflow-hidden rounded-xl border border-border',
          'pl-3 transition-[background-color,border-color] duration-(--duration-fast)',
          'hover:border-border-strong',
          node.state === 'running' && 'exp-card-running',
          approval !== null && 'exp-card-approval',
          leadState === 'idle' && 'exp-card-lead',
          leadState === 'active' && 'exp-card-lead-active',
          leadState === 'walked' && 'exp-card-lead-walked',
        )}
        style={
          {
            background: `color-mix(in srgb, ${profile.accent} 10%, var(--surface))`,
            '--exp-accent': profile.accent,
            // 描边与脚印永远同色：待深挖取线索的暖橙，跟进中取跟进连线的青，已走过取中性灰
            '--exp-lead':
              leadState === 'active' ? PURSUES_ACCENT : leadState === 'walked' ? 'var(--text-secondary)' : LEAD_ACCENT,
            // 审批的描边与手掌同色：三态只换颜色（见 APPROVAL_ACCENT）
            '--exp-approval': approval ? APPROVAL_ACCENT[approval] : undefined,
          } as CSSProperties
        }
      >
        {/* 头部右侧给角标让位 */}
        <div className={cn('flex items-center gap-1.5 pt-2', cornerMark ? 'pr-9' : 'pr-3')}>
          <Icon className="h-3.5 w-3.5 flex-shrink-0" style={{ color: profile.accent }} />
          <span className="text-2xs font-semibold text-text-secondary">{profile.label}</span>
          {chips.priority && (
            <span
              className="ml-auto rounded bg-surface-2 px-1 py-px font-mono text-2xs font-semibold"
              style={{ color: chips.priority.color }}
              title="优先级（P0 关键 / P1 高 / P2 中 / P3 低）"
            >
              {chips.priority.code}
            </span>
          )}
          {chips.urgent && (
            <span
              className="ml-auto rounded bg-surface-2 px-1 py-px text-2xs font-semibold text-status-warning"
              title="加急：规划者判定这一步不做、同批其余动作都做不成或白做；空位不够时先派"
            >
              加急
            </span>
          )}
        </div>

        {/* 被更正的事实：主文本划掉——它留在图上，但不再是真的（理由在详情面板） */}
        <p
          className={cn('mt-1 line-clamp-2 pr-3 text-xs leading-[18px] text-text', chips.corrected && 'line-through')}
          title={title}
        >
          {title}
        </p>

        {/* 徽章行统一语法：可选色点 + 中性文字——色相只落在点上，文字永可读 */}
        <div className="mt-auto flex items-center gap-1.5 overflow-hidden pb-2 pr-3 text-2xs text-text-secondary">
          {chips.state && (
            <span className="inline-flex flex-shrink-0 items-center gap-1">
              <span className={cn('h-1.5 w-1.5 rounded-full', chips.state.dotClass)} />
              {chips.state.label}
            </span>
          )}
          {chips.category && <span className="flex-shrink-0">{chips.category}</span>}
          {chips.claimClass && (
            <span className="truncate" title={chips.claimClass}>
              {chips.claimClass}
            </span>
          )}
          {chips.verification && <span className="flex-shrink-0">{chips.verification}</span>}
          {chips.corrected && <span className="flex-shrink-0">已被更正</span>}
        </div>

        <Handle
          type="target"
          position={Position.Left}
          style={{ width: 7, height: 7, background: profile.accent, border: '2px solid var(--surface)' }}
        />
        <Handle
          type="source"
          position={Position.Right}
          style={{ width: 7, height: 7, background: profile.accent, border: '2px solid var(--surface)' }}
        />
      </div>
      {leadState === 'idle' && <LeadMark title={leadHint({ closed: false, detail: '', spec: chips.lead!.spec })} />}
      {leadState === 'active' && <LeadMarkActive title={leadHint({ closed: false, detail: '', spec: chips.lead!.spec })} />}
      {leadState === 'walked' && <LeadMarkWalked title={`已走过的线索（${chips.lead!.detail}）`} />}
      {approval !== null && <ApprovalMark state={approval} title={approvalTitle} />}
    </>
  )
})

ExplorationNodeCard.displayName = 'ExplorationNodeCard'
