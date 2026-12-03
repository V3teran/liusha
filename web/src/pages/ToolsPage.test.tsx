import { afterEach, describe, expect, it, vi, beforeEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import userEvent from '@testing-library/user-event'
import { ToolsPage } from './ToolsPage'
import { listTools, getTool, assignTool } from '@/api/config'
import type { Tool, ToolAgent, ToolAvailability, ToolDetail, ToolKind } from '@/api/types'
import { Toaster } from '@/components/ui/toast'
import {
  createWebSearchService,
  diagnoseWebSearchService,
  getWebSearch,
  updateWebSearchService,
  type WebSearchSetup,
} from '@/api/webSearch'

vi.mock('@/api/config', () => ({
  listTools: vi.fn(),
  getTool: vi.fn(),
  assignTool: vi.fn(),
}))

vi.mock('@/api/webSearch', () => ({
  getWebSearch: vi.fn(),
  createWebSearchService: vi.fn(),
  updateWebSearchService: vi.fn(),
  deleteWebSearchService: vi.fn(),
  reorderWebSearchServices: vi.fn(),
  diagnoseWebSearchService: vi.fn(),
}))

const mList = listTools as unknown as ReturnType<typeof vi.fn>
const mGet = getTool as unknown as ReturnType<typeof vi.fn>
const mAssign = assignTool as unknown as ReturnType<typeof vi.fn>

function agent(code: string, name: string, involved: boolean): ToolAgent {
  return { code, name, involved }
}

function tool(
  name: string,
  kind: ToolKind,
  category: string,
  categoryName = category,
  availability: ToolAvailability | null = 'available',
): Tool {
  return { name, kind, category, category_name: categoryName, description: `${name} 的描述`, sort_order: 0, availability }
}

const FN = tool('credential_read', 'function', 'credentials')
const CLI = tool('nmap', 'cli', 'recon', '信息收集')

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <ToolsPage />
      <Toaster />
    </QueryClientProvider>,
  )
}

function detailOf(t: Tool, agents: ToolAgent[] = []): ToolDetail {
  return { tool: t, agents }
}

describe('ToolsPage', () => {
  beforeEach(() => {
    mList.mockReset()
    mGet.mockReset()
    mAssign.mockReset()
    mGet.mockImplementation((name: string) =>
      Promise.resolve(detailOf(name === 'nmap' ? CLI : FN)),
    )
  })

  it('挂载加载工具目录并渲染分组列表行', async () => {
    mList.mockResolvedValue({ tools: [FN, CLI], total: 2 })
    renderPage()
    expect(await screen.findByText('credential_read')).toBeTruthy()
    expect(screen.getByText('nmap')).toBeTruthy()
    // 分组头用后端下发的分类显示名，不显示分类码。
    expect(screen.getAllByText('信息收集').length).toBeGreaterThan(0)
    expect(screen.queryByText('recon')).toBeNull()
  })

  it('沙盒未安装的工具：列表行标「未安装」，详情提示已允许的智能体运行时不可用', async () => {
    const missing = tool('sqlmap', 'cli', 'injection', '注入', 'not_installed')
    mList.mockResolvedValue({ tools: [missing], total: 1 })
    mGet.mockResolvedValue(detailOf(missing, [agent('executor', '执行者', true), agent('planner', '规划者', false)]))
    renderPage()
    expect(await screen.findByRole('note')).toHaveTextContent('沙盒未安装：装配它的 1 个智能体运行时无法调用')
    expect(screen.getAllByText('未安装').length).toBeGreaterThan(0)
  })

  it('状态未知时详情如实显示，不误报不可用', async () => {
    const unknown = tool('nuclei', 'cli', 'vulnscan', '漏洞扫描', null)
    mList.mockResolvedValue({ tools: [unknown], total: 1 })
    mGet.mockResolvedValue(detailOf(unknown, [agent('executor', '执行者', true)]))
    renderPage()
    expect(await screen.findByText('状态未知')).toBeTruthy()
    expect(screen.queryByText('未安装')).toBeNull()
    expect(screen.queryByRole('note')).toBeNull()
  })

  describe('web_search 的搜索服务', () => {
    const mWS = getWebSearch as unknown as ReturnType<typeof vi.fn>
    const mCreate = createWebSearchService as unknown as ReturnType<typeof vi.fn>
    const mUpdate = updateWebSearchService as unknown as ReturnType<typeof vi.fn>
    const mDiagnose = diagnoseWebSearchService as unknown as ReturnType<typeof vi.fn>
    const protocols = [
      { protocol: 'tavily_search', label: 'Tavily', default_endpoint: 'https://api.tavily.com/search', key_required: true },
      { protocol: 'bocha_web_search', label: '博查', default_endpoint: 'https://api.bochaai.com/v1/web-search', key_required: true },
      { protocol: 'searxng_search', label: 'SearXNG', default_endpoint: '', key_required: false },
    ]
    const WS = tool('web_search', 'function', 'web', '公开网页', 'not_connected')

    beforeEach(() => {
      mWS.mockReset()
      mCreate.mockReset()
      mUpdate.mockReset()
      mDiagnose.mockReset()
      mList.mockResolvedValue({ tools: [WS], total: 1 })
      mGet.mockResolvedValue(detailOf(WS, [agent('executor', '执行者', true)]))
    })

    it('没接入时标「未接入」并提示添加；添加一个自建实例', async () => {
      const empty: WebSearchSetup = { services: [], protocols }
      mWS.mockResolvedValue(empty)
      mCreate.mockResolvedValue({})
      renderPage()
      expect(await screen.findByRole('note')).toHaveTextContent('没有接入搜索服务：装配它的 1 个智能体运行时无法调用')
      expect(await screen.findByText(/还没有接入搜索服务/)).toBeTruthy()

      const user = userEvent.setup()
      await user.click(screen.getByRole('button', { name: '添加' }))
      await user.selectOptions(screen.getByLabelText('搜索服务协议'), 'searxng_search')
      await user.type(screen.getByLabelText('搜索服务地址'), 'http://127.0.0.1:8888/search')
      await user.click(screen.getByRole('button', { name: '保存' }))
      await waitFor(() =>
        expect(mCreate).toHaveBeenCalledWith({
          protocol: 'searxng_search',
          endpoint: 'http://127.0.0.1:8888/search',
          api_key: undefined,
          clear_api_key: undefined,
          enabled: true,
        }),
      )
    })

    it('列出已接入的服务（不回显密钥），测试结果就地显示', async () => {
      mWS.mockResolvedValue({
        services: [
          { id: 'a', protocol: 'tavily_search', label: 'Tavily', endpoint: 'https://api.tavily.com/search', key_present: true, key_last4: 'abcd', enabled: true, position: 1, updated_at: '' },
          { id: 'b', protocol: 'bocha_web_search', label: '博查', endpoint: 'https://api.bochaai.com/v1/web-search', key_present: true, key_last4: 'wxyz', enabled: true, position: 2, updated_at: '' },
        ],
        protocols,
      })
      mDiagnose.mockResolvedValue({ ok: false, duration_ms: 12, failure: 'rejected', reason: '密钥无效、无权访问或余额不足（HTTP 401）' })
      renderPage()
      const first = await screen.findByLabelText('搜索服务 1：Tavily')
      expect(first).toHaveTextContent('密钥 ····abcd')
      expect(screen.getByLabelText('搜索服务 2：博查')).toBeTruthy()

      const user = userEvent.setup()
      await user.click(screen.getAllByRole('button', { name: '测试' })[0])
      expect(await screen.findByText('接入有误：密钥无效、无权访问或余额不足（HTTP 401）')).toBeTruthy()
      expect(mDiagnose).toHaveBeenCalledWith({ id: 'a', protocol: 'tavily_search', endpoint: 'https://api.tavily.com/search' })
    })
  })

  it('自动选中首项并在右栏常驻面板展示全量智能体（已装配者高亮）', async () => {
    mList.mockResolvedValue({ tools: [FN], total: 1 })
    mGet.mockResolvedValue(
      detailOf(FN, [agent('recon', '侦察智能体', true), agent('web', 'Web 智能体', false)]),
    )
    renderPage()
    // 无需点击：主从视图恒有选中，首项自动加载。
    await waitFor(() => expect(mGet).toHaveBeenCalledWith('credential_read'))
    expect(screen.getByText(/装配到智能体/)).toBeTruthy()
    // 全量智能体都在（含未装配者）；involved 由后端下发驱动高亮（aria-pressed）。
    const recon = await screen.findByRole('button', { name: '侦察智能体' })
    const web = screen.getByRole('button', { name: 'Web 智能体' })
    expect(recon.getAttribute('aria-pressed')).toBe('true')
    expect(web.getAttribute('aria-pressed')).toBe('false')
  })

  it('点击未装配智能体，回存追加该工具后高亮', async () => {
    mList.mockResolvedValue({ tools: [FN], total: 1 })
    // 假后端：装配写入后，再取详情即反映新的装配态（成功后会重拉权威值）。
    let involved = false
    mGet.mockImplementation(() => Promise.resolve(detailOf(FN, [agent('web', 'Web 智能体', involved)])))
    mAssign.mockImplementation(() => {
      involved = true
      return Promise.resolve(undefined)
    })
    renderPage()
    const web = await screen.findByRole('button', { name: 'Web 智能体' })
    expect(web.getAttribute('aria-pressed')).toBe('false')
    await userEvent.click(web)
    // 调后端装配（工具名、code、involved=true）。
    await waitFor(() => expect(mAssign).toHaveBeenCalledWith('credential_read', 'web', true))
    // 乐观翻转即时高亮。
    await waitFor(() =>
      expect(
        screen.getByRole('button', { name: 'Web 智能体' }).getAttribute('aria-pressed'),
      ).toBe('true'),
    )
  })

  it('点选另一行切换详情', async () => {
    mList.mockResolvedValue({ tools: [FN, CLI], total: 2 })
    renderPage()
    await screen.findByText('credential_read')
    await waitFor(() => expect(mGet).toHaveBeenCalledWith('credential_read'))
    await userEvent.click(screen.getByText('nmap'))
    await waitFor(() => expect(mGet).toHaveBeenCalledWith('nmap'))
  })

  it('切换种类段触发按 kind 过滤取数', async () => {
    mList.mockResolvedValue({ tools: [FN, CLI], total: 2 })
    renderPage()
    await screen.findByText('credential_read')
    mList.mockResolvedValue({ tools: [CLI], total: 1 })
    // 「外部工具」（KIND_LABEL.cli）既是种类段按钮也是分组头/徽章文案，取文本恰为该值的段按钮。
    const cliSegment = screen
      .getAllByText('外部工具')
      .find((el) => el.tagName === 'BUTTON' && el.textContent === '外部工具')
    expect(cliSegment).toBeTruthy()
    await userEvent.click(cliSegment!)
    await waitFor(() => expect(mList.mock.calls.some((c) => c[0]?.kind === 'cli')).toBe(true))
  })

  // 详情取数失败要说出来并可重试，不能伪装成「未选择」。
  it('详情加载失败显示错误与重试', async () => {
    mList.mockResolvedValue({ tools: [FN], total: 1 })
    mGet.mockRejectedValueOnce(new Error('后端不可用'))
    renderPage()
    expect(await screen.findByRole('alert')).toHaveTextContent('后端不可用')
    expect(screen.queryByText('未选择工具')).toBeNull()
    mGet.mockResolvedValue(detailOf(FN))
    await userEvent.click(screen.getByRole('button', { name: '重试' }))
    await waitFor(() => expect(screen.queryByRole('alert')).toBeNull())
  })

  // 在 A 上装配，未落定前切到 B；A 的写入失败只回滚 A，不把 B 显示成已装配。
  it('装配失败只回滚发起写入的工具', async () => {
    mList.mockResolvedValue({ tools: [FN, CLI], total: 2 })
    mGet.mockImplementation((name: string) =>
      Promise.resolve(name === 'nmap' ? detailOf(CLI, [agent('web', 'Web 智能体', false)]) : detailOf(FN, [agent('web', 'Web 智能体', false)])),
    )
    let reject!: (e: Error) => void
    mAssign.mockImplementation(() => new Promise((_r, rj) => (reject = rj)))
    renderPage()
    await userEvent.click(await screen.findByRole('button', { name: 'Web 智能体' }))
    await userEvent.click(screen.getByText('nmap'))
    await waitFor(() => expect(mGet).toHaveBeenCalledWith('nmap'))
    reject(new Error('保存失败'))
    expect(await screen.findByText('保存失败')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Web 智能体' }).getAttribute('aria-pressed')).toBe('false')
  })

  it('目录为空：显示「暂无工具」', async () => {
    mList.mockResolvedValue({ tools: [], total: 0 })
    renderPage()
    expect(await screen.findByText('暂无工具')).toBeTruthy()
  })

  // 种类筛选下为空是「没有匹配」，不能误报目录为空。
  it('筛选无结果：显示「没有匹配的工具」', async () => {
    mList.mockResolvedValue({ tools: [], total: 0 })
    renderPage()
    await screen.findByText('暂无工具')
    const cliSegment = screen.getAllByRole('button').find((b) => b.textContent === '外部工具')
    await userEvent.click(cliSegment!)
    expect(await screen.findByText('没有匹配的工具')).toBeTruthy()
  })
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

describe('ToolsPage 窄屏（< 768）主从单栏', () => {
  beforeEach(() => {
    mList.mockReset()
    mGet.mockReset()
    mList.mockResolvedValue({ tools: [FN, CLI], total: 2 })
    mGet.mockImplementation((name: string) => Promise.resolve(detailOf(name === 'nmap' ? CLI : FN)))
  })
  afterEach(() => vi.unstubAllGlobals())

  it('先只显示列表；点选工具进入详情，「返回工具列表」回到列表', async () => {
    stubViewport(390)
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByText('nmap'))
    expect(screen.queryByRole('region', { name: '工具列表' })).toBeNull()
    await waitFor(() => expect(mGet).toHaveBeenLastCalledWith('nmap'))
    await user.click(screen.getByRole('button', { name: '返回工具列表' }))
    expect(screen.getByRole('region', { name: '工具列表' })).toBeInTheDocument()
  })

  it('宽屏双栏并存，无返回按钮', async () => {
    stubViewport(1440)
    renderPage()
    expect(await screen.findByRole('region', { name: '工具列表' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '返回工具列表' })).toBeNull()
  })
})
