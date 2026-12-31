import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { AppShell } from './AppShell'
import { useTheme } from '@/hooks/useTheme'
import { useAuthStore } from '@/stores/auth'
import { countPendingApprovals } from '@/api/governance'
import { logout } from '@/api/auth'

vi.mock('@/hooks/useTheme')

// 壳体测试默认已登录；首屏探测用例从 checking 开始。
vi.mock('@/api/auth', () => ({
  me: vi.fn(async () => ({ username: 'tester' })),
  login: vi.fn(),
  logout: vi.fn(),
  changePassword: vi.fn(),
}))

// 侧栏品牌行的版本号取自 GET /version：jsdom 无 fetch，给定一个固定版本
vi.mock('@/api/version', () => ({ getVersion: vi.fn(async () => ({ version: '0.15.0' })) }))

// 侧栏「审批」角标的数（待批准的审批）：缺省没有，有专门用例
vi.mock('@/api/governance', () => ({ countPendingApprovals: vi.fn(async () => 0) }))

const mockedUseTheme = useTheme as unknown as ReturnType<typeof vi.fn>
const mPending = countPendingApprovals as unknown as ReturnType<typeof vi.fn>

function LoginProbe() {
  return <div>LOGIN-PAGE {useLocation().search}</div>
}

function renderShell(initialPath: string, withLoginRoute = false) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[initialPath]}>
        <Routes>
          {withLoginRoute && <Route path="/login" element={<LoginProbe />} />}
          <Route path="/conversations/direct" element={<AppShell />}>
            <Route index element={<div>child-active</div>} />
          </Route>
          <Route path="/findings" element={<AppShell />}>
            <Route index element={<div>child-findings</div>} />
          </Route>
          <Route path="/exploration-graph" element={<AppShell />}>
            <Route index element={<div>child-exploration-graph</div>} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

describe('AppShell', () => {
  beforeEach(() => {
    // 壳体测试默认已登录（守卫行为有专门用例）。
    useAuthStore.setState({ status: 'authenticated', username: 'tester' })
  })

  it('未登录（anonymous）时守卫转入 /login，不渲染壳体', () => {
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
    useAuthStore.setState({ status: 'anonymous', username: '' })
    renderShell('/conversations/direct', true)

    // 记住原来要去的页面，登录后回到这里
    expect(screen.getByText('LOGIN-PAGE ?next=%2Fconversations%2Fdirect')).toBeTruthy()
    expect(screen.queryByText('工作群')).toBeNull()
  })

  it.each(['成功', '失败'])('主动退出请求%s时，登录页不带刚离开的页面和筛选条件', async (outcome) => {
    if (outcome === '失败') vi.mocked(logout).mockRejectedValueOnce(new Error('会话已失效'))
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
    const user = userEvent.setup()
    renderShell('/findings?search=example', true)
    await user.click(screen.getByRole('button', { name: '账号 tester' }))
    await user.click(await screen.findByRole('menuitem', { name: '退出登录' }))
    expect(await screen.findByText(/^LOGIN-PAGE/)).toHaveTextContent(/^LOGIN-PAGE$/)
    expect(screen.queryByText('child-findings')).toBeNull()
  })

  it('登录态探测中（checking）渲染品牌 splash，探测成功后进入壳体', async () => {
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
    useAuthStore.setState({ status: 'checking', username: '' })
    const { container } = renderShell('/conversations/direct')

    expect(container.querySelector('img[alt="liusha"]')).toBeTruthy()
    expect(screen.queryByText('工作群')).toBeNull()
    expect(await screen.findByText('child-active')).toBeInTheDocument()
  })

  it('侧栏底部渲染账号头像按钮（中性账号图标，非用户名首字母）', () => {
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
    renderShell('/conversations/direct')

    const btn = screen.getByLabelText('账号 tester')
    expect(btn).toBeTruthy()
    expect(btn.querySelector('svg')).toBeTruthy()
    expect(btn).not.toHaveTextContent('T')
  })

  it('侧栏品牌行显示程序版本（取自 GET /version）', async () => {
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
    renderShell('/conversations/direct')
    expect(await screen.findByText('v0.15.0')).toBeTruthy()
  })

  it('渲染全部导航项', () => {
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
    renderShell('/conversations/direct')

    expect(screen.getByText('工作群')).toBeTruthy()
    expect(screen.getByText('发现')).toBeTruthy()
    expect(screen.getByText('探索图')).toBeTruthy()
    expect(screen.getByText('模型调用')).toBeTruthy()
    expect(screen.getByText('凭证库')).toBeTruthy()
    expect(screen.getByText('智能体')).toBeTruthy()
    expect(screen.getByRole('link', { name: '系统' })).toHaveAttribute('href', '/settings')
  })

  it('「审批」的角标进链接的可访问名：读作「审批 待批准 3」（数字与词之间有间隔）', async () => {
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
    mPending.mockResolvedValue(3)
    try {
      renderShell('/conversations/direct')
      expect(await screen.findByRole('link', { name: /^审批\s*待批准 3$/ })).toBeTruthy()
    } finally {
      mPending.mockResolvedValue(0)
    }
  })

  it('渲染子路由内容（Outlet）', () => {
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
    renderShell('/conversations/direct')
    expect(screen.getByText('child-active')).toBeTruthy()
  })

  it('当前路径对应的导航项高亮', () => {
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
    renderShell('/conversations/direct')

    const activeLink = screen.getByText('工作群').closest('a')
    const inactiveLink = screen.getByText('发现').closest('a')
    expect(activeLink).toHaveAttribute('aria-current', 'page')
    expect(inactiveLink).not.toHaveAttribute('aria-current')
  })

  it('工作群导航项在 /conversations 任意子路径下都高亮（startsWith 匹配）', () => {
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
    renderShell('/conversations/direct')
    const activeLink = screen.getByText('工作群').closest('a')
    expect(activeLink).toHaveAttribute('aria-current', 'page')
  })

  it('切换路径后不同导航项高亮', () => {
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
    renderShell('/findings')

    const findingsLink = screen.getByText('发现').closest('a')
    const conversationsLink = screen.getByText('工作群').closest('a')
    expect(findingsLink).toHaveAttribute('aria-current', 'page')
    expect(conversationsLink).not.toHaveAttribute('aria-current')
  })

  it('dark 主题下显示太阳图标（切换到浅色），点击调用 toggle', async () => {
    const toggle = vi.fn()
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle })
    const user = userEvent.setup()
    renderShell('/conversations/direct')

    const btn = screen.getByLabelText('切换到浅色模式')
    expect(btn).toBeTruthy()
    await user.click(btn)
    expect(toggle).toHaveBeenCalledTimes(1)
  })

  it('light 主题下显示月亮图标（切换到深色）', () => {
    mockedUseTheme.mockReturnValue({ theme: 'light', toggle: vi.fn() })
    renderShell('/conversations/direct')

    expect(screen.getByLabelText('切换到深色模式')).toBeTruthy()
  })

  it('导航按「作业 / 观测 / 配置」分组，组名可被读屏识别', () => {
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
    renderShell('/conversations/direct')

    const work = screen.getByRole('group', { name: '作业' })
    const observe = screen.getByRole('group', { name: '观测' })
    const config = screen.getByRole('group', { name: '配置' })
    expect(within(work).getByText('任务')).toBeTruthy()
    expect(within(observe).getByText('服务器')).toBeTruthy()
    expect(within(observe).getByText('操作')).toBeTruthy()
    expect(within(observe).getByText('模型调用')).toBeTruthy()
    expect(within(config).getByText('系统')).toBeTruthy()
    expect(within(config).getByText('模型')).toBeTruthy()
  })

  // 页面地址是资源名的一级路径，与后端接口的资源同名；不按侧边栏的分组再加一层前缀。
  it('导航项的地址是资源名的一级路径', () => {
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
    renderShell('/conversations/direct')
    const hrefOf = (name: string) => screen.getByRole('link', { name }).getAttribute('href')
    expect(hrefOf('智能体')).toBe('/agents')
    expect(hrefOf('场景')).toBe('/scenarios')
    expect(hrefOf('工具')).toBe('/tools')
    expect(hrefOf('技能')).toBe('/skills')
    expect(hrefOf('模型')).toBe('/models')
    expect(hrefOf('系统')).toBe('/settings')
    expect(hrefOf('服务器')).toBe('/logs')
    expect(hrefOf('操作')).toBe('/audit')
    expect(hrefOf('模型调用')).toBe('/model-calls')
  })

  it('当前页导航项带 aria-current="page"', () => {
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
    renderShell('/findings')
    expect(screen.getByText('发现').closest('a')).toHaveAttribute('aria-current', 'page')
    expect(screen.getByText('工作群').closest('a')).not.toHaveAttribute('aria-current')
  })
})

describe('AppShell 响应式', () => {
  beforeEach(() => {
    useAuthStore.setState({ status: 'authenticated', username: 'tester' })
    mockedUseTheme.mockReturnValue({ theme: 'dark', toggle: vi.fn() })
  })
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  // 按视口宽度模拟 matchMedia（只解析 min-width 断点）。
  function stubViewport(width: number) {
    vi.stubGlobal(
      'matchMedia',
      vi.fn((q: string) => ({
        matches: Number(/min-width:\s*(\d+)px/.exec(q)?.[1] ?? 0) <= width,
        addEventListener: () => {},
        removeEventListener: () => {},
      })),
    )
  }

  it('平板宽度（768–1023）强制图标栏：导航项文字收起、读屏仍按名字认得出', () => {
    stubViewport(900)
    renderShell('/conversations/direct')
    expect(screen.queryByText('发现', { ignore: '.sr-only' })).toBeNull()
    expect(screen.getByRole('link', { name: '发现' })).toBeTruthy()
    expect(screen.queryByLabelText('收起侧边栏')).toBeNull()
  })

  it('图标栏里标签文字收起，「审批」的角标仍读得到：链接的名字由藏起来的标签与角标拼成', async () => {
    stubViewport(900)
    mPending.mockResolvedValue(3)
    try {
      renderShell('/conversations/direct')
      expect(await screen.findByRole('link', { name: /^审批\s*待批准 3$/ })).toBeTruthy()
      // 数字不显示，只有图标右上角的一个小圆点
      expect(screen.queryByText('3', { ignore: '.sr-only' })).toBeNull()
    } finally {
      mPending.mockResolvedValue(0)
    }
  })

  it('手机宽度（< 768）侧栏收入抽屉：菜单按钮打开，Esc 关闭', async () => {
    stubViewport(390)
    const user = userEvent.setup()
    renderShell('/conversations/direct')

    expect(screen.queryByRole('link', { name: '发现' })).toBeNull()
    await user.click(screen.getByRole('button', { name: '打开导航' }))
    const drawer = screen.getByRole('dialog', { name: '导航' })
    expect(within(drawer).getByText('发现')).toBeTruthy()

    await user.keyboard('{Escape}')
    expect(screen.queryByRole('dialog', { name: '导航' })).toBeNull()
  })

  it('手机抽屉内点击导航项后自动关闭', async () => {
    stubViewport(390)
    const user = userEvent.setup()
    renderShell('/conversations/direct')

    await user.click(screen.getByRole('button', { name: '打开导航' }))
    await user.click(within(screen.getByRole('dialog', { name: '导航' })).getByText('发现'))
    expect(screen.queryByRole('dialog', { name: '导航' })).toBeNull()
    expect(screen.getByText('child-findings')).toBeTruthy()
  })

  it('手机抽屉内账号菜单可用：修改密码弹窗能从模态抽屉里打开', async () => {
    // 模态抽屉打开期间 body 为 pointer-events:none；菜单若不在 Radix 分层栈里就点不到。
    stubViewport(390)
    const user = userEvent.setup()
    renderShell('/conversations/direct')

    await user.click(screen.getByRole('button', { name: '打开导航' }))
    await user.click(within(screen.getByRole('dialog', { name: '导航' })).getByLabelText('账号 tester'))
    await user.click(await screen.findByRole('menuitem', { name: '修改密码' }))
    expect(await screen.findByRole('dialog', { name: '修改密码' })).toBeTruthy()
  })

  it('main 与侧栏是定位元素：裁剪容器同时是里面绝对定位后代的包含块', () => {
    // 绝对定位后代以最近的定位祖先为包含块，没有则取视口——sr-only 的文本停在静态位置却挂在
    // 视口上，不受页面滚动层的裁剪，落在视口下方就把文档撑出一段可滚高度（概览页曾因此在内层
    // 滚到底后整个外壳被推上去，底下露出画布）。裁剪容器（overflow 不是 visible）必须自己定位。
    renderShell('/conversations/direct')
    expect(screen.getByRole('main').className).toMatch(/\brelative\b/)
    expect(screen.getByRole('complementary', { name: '侧栏' }).className).toMatch(/\brelative\b/)
  })
})
