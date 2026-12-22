import { useRef } from 'react'
import { Link } from 'react-router-dom'
import * as DropdownMenu from '@radix-ui/react-dropdown-menu'
import type { WorkgroupPanel } from '@/features/workgroup/useWorkgroup'
import { Clock3, Ellipsis, Megaphone, Pencil, Trash2, Users } from 'lucide-react'
import type { Conversation } from '@/api/types'
import { taskJumps } from '@/features/relations/taskJumps'

/** 任务进行中不能删除工作群的说明：菜单项的悬停提示与删除被拒时的提示同一句话。 */
export const TASK_ACTIVE_HINT = '任务进行中，不能删除工作群；先在工作群里停止任务，任务结束后再删'

const ITEM_CLASS =
  'flex w-full cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-left text-xs text-text outline-none data-[highlighted]:bg-surface-2'

/**
 * 会话行的「⋯」菜单（Radix DropdownMenu，层级走 app-menu）：成员与公告 + 去处 + 重命名 + 删除（任务进行中禁删）。
 *
 * 去处都只看这个会话的（规则见 taskJumps）：任务、发现、探索图要有任务才有；「模型调用」普通会话
 * 也有——助手的调用记在它名下。这是会话相关去处的唯一入口，工作群页顶栏不放。
 * 由 ConversationList 持有重命名 / 删除逻辑，本组件只负责菜单本身。
 */
export function ConvMenu({
  conv,
  deleting,
  onOpenChange,
  onWorkgroup,
  onRename,
  onDelete,
}: {
  conv: Conversation
  deleting: string | null
  /** 菜单开合（列表据此暂停轮询，不在操作中途刷新列表） */
  onOpenChange?: (open: boolean) => void
  onWorkgroup?: (panel: WorkgroupPanel) => void
  onRename: (c: Conversation) => void
  onDelete: (c: Conversation) => void
}) {
  // 规则自己决定哪些去处成立：没有任务就没有任务、发现、探索图；模型调用不依赖任务
  const jumps = taskJumps(
    {
      taskId: conv.task_id,
      conversationId: conv.id,
      source: conv.source ?? '',
      findingCount: conv.finding_count ?? 0,
      from: 'conversation',
    },
    ['task', 'findings', 'exploration', 'modelCall'],
  )
  // 选了「重命名」：菜单收起后焦点留给行内的重命名输入框，不交还给 ⋯ 按钮
  const toRenameRef = useRef(false)
  return (
    <DropdownMenu.Root modal={false} onOpenChange={onOpenChange}>
      <DropdownMenu.Trigger asChild>
        <button
          type="button"
          title="更多"
          aria-label="更多"
          // 不冒泡到行：点 ⋯ 不等于点开这个对话
          onClick={(e) => e.stopPropagation()}
          className="hover-reveal mt-0.5 flex h-6 w-6 flex-shrink-0 items-center justify-center rounded-md text-text-secondary hover:bg-surface"
        >
          <Ellipsis aria-hidden className="h-4 w-4" />
        </button>
      </DropdownMenu.Trigger>
      <DropdownMenu.Portal>
        <DropdownMenu.Content
          className="app-menu min-w-[148px] rounded-lg border border-border bg-surface p-1 shadow-lg"
          align="end"
          sideOffset={4}
          collisionPadding={8}
          onClick={(e) => e.stopPropagation()}
          onCloseAutoFocus={(e) => {
            if (toRenameRef.current) {
              e.preventDefault()
              toRenameRef.current = false
            }
          }}
        >
          {onWorkgroup && (
            <>
              <DropdownMenu.Item className={ITEM_CLASS} onSelect={() => onWorkgroup('members')}>
                <Users className="h-3.5 w-3.5" />{conv.task_id ? '群成员' : '会话成员'}
              </DropdownMenu.Item>
              {conv.task_id && (
                <DropdownMenu.Item className={ITEM_CLASS} onSelect={() => onWorkgroup('announcement')}>
                  <Megaphone className="h-3.5 w-3.5" />群公告
                </DropdownMenu.Item>
              )}
              <DropdownMenu.Separator className="my-1 h-px bg-border-subtle" />
            </>
          )}
          {jumps.map((j) => (
            <DropdownMenu.Item key={j.target} asChild className={ITEM_CLASS}>
              <Link to={j.to}>
                <j.icon className="h-3.5 w-3.5" />
                {j.label}
              </Link>
            </DropdownMenu.Item>
          ))}
          {jumps.length > 0 && <DropdownMenu.Separator className="my-1 h-px bg-border-subtle" />}
          <DropdownMenu.Item
            onSelect={() => {
              toRenameRef.current = true
              onRename(conv)
            }}
            className={ITEM_CLASS}
          >
            <Pencil className="h-3.5 w-3.5" />
            重命名
          </DropdownMenu.Item>
          {conv.run_status === 'active' ? (
            <DropdownMenu.Item
              disabled
              title={TASK_ACTIVE_HINT}
              className={`${ITEM_CLASS} cursor-default text-text-secondary opacity-50`}
            >
              <Clock3 className="h-3.5 w-3.5" />
              任务进行中 · 先停止再删
            </DropdownMenu.Item>
          ) : (
            <DropdownMenu.Item
              disabled={deleting === conv.id}
              onSelect={() => onDelete(conv)}
              className={`${ITEM_CLASS} data-[highlighted]:bg-status-error/15 data-[highlighted]:text-status-error data-[disabled]:opacity-50`}
            >
              <Trash2 className="h-3.5 w-3.5" />
              {conv.task_id ? '删除工作群' : '删除会话'}
            </DropdownMenu.Item>
          )}
        </DropdownMenu.Content>
      </DropdownMenu.Portal>
    </DropdownMenu.Root>
  )
}
