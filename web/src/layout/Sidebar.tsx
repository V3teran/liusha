import { Link, useLocation } from 'react-router-dom'
import { Moon, Sun } from 'lucide-react'
import { useTheme } from '@/hooks/useTheme'
import { PaneToggle } from '@/components/ui/PaneToggle'
import { UserMenu } from '@/features/auth/UserMenu'
import { cn } from '@/lib/utils'
import { usePendingApprovalCount } from '@/features/governance/useGovernanceQueries'
import { NAV_GROUPS, type NavItem } from './navigation'
import { AppVersion, formatVersion } from './AppVersion'
import { useVersion } from './useVersionQueries'

interface SidebarProps {
  /** 图标栏形态（80px，仅图标 + 悬停原生 tooltip） */
  rail: boolean
  /** 收起/展开开关；不传则不渲染（视口强制形态下用户不可切换） */
  onToggleRail?: () => void
  /** 点击导航项后的回调（抽屉形态下用于关闭抽屉） */
  onNavigate?: () => void
}

/**
 * 品牌徽记：所有语境统一用同一枚应用图标（黑剪影 + 近白渐变容器，与登录页、favicon
 * 完全一致）。资产自带浅底圆角容器与发丝描边，深浅主题下都能与背景分离；外面不再
 * 套容器——套 accent 着色容器会成灰底小剪影，与登录页对不上。
 */
export function BrandMark({ className, title }: { className?: string; title?: string }) {
  return <img src="/brand/app-icon.svg" alt="liusha" title={title} className={cn('flex-shrink-0', className ?? 'h-9 w-9')} />
}

/**
 * 侧栏内容（品牌行 + 分组导航 + 账号/主题控制）。桌面常驻侧栏与手机抽屉共用同一份内容，
 * 两种外壳只决定它放在哪里、以何种宽度出现。
 */
export function Sidebar({ rail, onToggleRail, onNavigate }: SidebarProps) {
  const { theme, toggle } = useTheme()
  const location = useLocation()
  const version = useVersion().data?.version

  return (
    <div className="flex h-full flex-col">
      {/* 品牌行：与页头同为 56px 高，与下方导航之间不画线——品牌标识不是导航的一项，
          一条横线会让它看起来像「导航栏的标题」。侧栏自己的底色已经把它和内容区分开 */}
      <div className={cn('flex h-14 flex-shrink-0 items-center px-3', rail && 'justify-center gap-1')}>
        {/* 图标栏里放不下版本号：挂在徽记的悬停提示上 */}
        <BrandMark title={rail && version ? `liusha ${formatVersion(version)}` : undefined} />
        {!rail && (
          <div className="ml-3 min-w-0 flex-1">
            <div className="flex min-w-0 items-baseline gap-1.5">
              <span className="brand-mark flex-shrink-0 font-mono text-base font-bold leading-tight tracking-tight">liusha</span>
              {version && <AppVersion version={version} />}
            </div>
            <span className="block truncate text-xs leading-tight text-text-tertiary">LLM 智能化渗透测试平台</span>
          </div>
        )}
        {onToggleRail && (
          <PaneToggle
            open={!rail}
            onToggle={onToggleRail}
            label={rail ? '展开侧边栏' : '收起侧边栏'}
            className={cn(!rail && 'ml-auto')}
          />
        )}
      </div>

      <nav aria-label="主导航" className="flex flex-1 flex-col overflow-y-auto overflow-x-hidden px-3 py-3">
        {NAV_GROUPS.map((group, gi) => {
          const headingId = `nav-group-${gi}`
          return (
            <div key={group.label} role="group" aria-labelledby={headingId} className={cn(gi > 0 && 'mt-3')}>
              {/* 组名：展开态为小号标题；图标栏态视觉上以分隔线代替，读屏仍可读到组名 */}
              <div
                id={headingId}
                className={cn(
                  rail
                    ? 'sr-only'
                    : 'px-3 pb-1.5 pt-1 text-2xs font-semibold uppercase tracking-wider text-text-tertiary',
                )}
              >
                {group.label}
              </div>
              {rail && gi > 0 && <div aria-hidden className="mx-2 mb-3 h-px bg-border" />}
              <ul className="flex flex-col gap-0.5">
                {group.items.map((item) => (
                  <li key={item.to}>
                    <SidebarLink item={item} rail={rail} active={location.pathname.startsWith(item.match ?? item.to)} onNavigate={onNavigate} />
                  </li>
                ))}
              </ul>
            </div>
          )
        })}
      </nav>

      {/* 底部控制栏：账号头像菜单（左）+ 主题切换（右）；图标栏态并排居中 */}
      <div
        className={cn(
          'flex flex-shrink-0 items-center gap-2 border-t border-border px-3 py-3.5',
          rail ? 'justify-center' : 'justify-between',
        )}
      >
        <UserMenu collapsed={rail} />
        <button
          type="button"
          onClick={toggle}
          aria-label={theme === 'dark' ? '切换到浅色模式' : '切换到深色模式'}
          className="rounded-lg p-2 text-text-secondary transition-colors hover:bg-surface-2 hover:text-text"
        >
          {theme === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
        </button>
      </div>
    </div>
  )
}

function SidebarLink({ item, rail, active, onNavigate }: { item: NavItem; rail: boolean; active: boolean; onNavigate?: () => void }) {
  const Icon = item.icon
  return (
    <Link
      to={item.to}
      onClick={onNavigate}
      title={rail ? item.label : undefined}
      // 用 Link 而非 NavLink：当前页由前缀匹配决定（/conversations/* 都算「对话」），
      // NavLink 只按自身 to 精确判定 aria-current，会漏掉聚合子路由。
      aria-current={active ? 'page' : undefined}
      className={cn(
        'group flex items-center rounded-lg text-sm font-medium transition-colors duration-(--duration-fast)',
        rail ? 'h-9 justify-center' : 'gap-3 px-3 py-1.5',
        active
          ? // 当前页用正文主色 + 中性底：「你在这里」是导航里对比最高的一项；其余项是次级灰，悬停转主色
            'bg-surface-3 text-text'
          : 'text-text-secondary hover:bg-surface-2 hover:text-text',
      )}
    >
      {/* 图标栏里标签文字收起：给读屏的名字由藏起来的同一份文字给，连同角标一起读出来
          （「审批 待批准 3」）。不用 aria-label 盖住内容——盖住了角标就读不到 */}
      {rail && <span className="sr-only">{item.label}</span>}
      <span className="relative flex-shrink-0">
        <Icon className="h-4.5 w-4.5" />
        {rail && item.badge && <NavBadge kind={item.badge} rail />}
      </span>
      {!rail && <span className="truncate">{item.label}</span>}
      {!rail && item.badge && <NavBadge kind={item.badge} rail={false} />}
    </Link>
  )
}

/** 导航条目上的计数角标：图标栏里是图标右上角的小圆点，展开时是标签右侧的数字。为 0 不显示。 */
function NavBadge({ kind, rail }: { kind: NonNullable<NavItem['badge']>; rail: boolean }) {
  const { data: count } = usePendingApprovalCount()
  if (kind !== 'pendingApprovals' || !count) return null
  // 角标说的是「什么有多少」。给读屏的是一句完整的话（「待批准 3」，数字与词之间有间隔）；看得见的
  // 数字对读屏藏起来，免得读成「待批准3」
  const shown = count > 99 ? '99+' : count
  return (
    <span className={rail ? 'absolute -right-1 -top-1 h-2 w-2 rounded-full bg-status-warning' : 'ml-auto rounded-full bg-status-warning px-1.5 text-xs font-semibold leading-5 tabular-nums text-white'}>
      <span className="sr-only">待批准 {shown}</span>
      {!rail && <span aria-hidden="true">{shown}</span>}
    </span>
  )
}
