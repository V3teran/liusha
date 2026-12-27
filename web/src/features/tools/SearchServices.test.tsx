import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { SearchProtocol, SearchService, SearchSetup } from '@/api/searchServices'
import { ConfirmHost } from '@/components/ui/confirm'
import { SearchServices } from './SearchServices'

// 数据层打桩：列表来自 useSearchServices，各写操作只记录 mutate 收到的参数。
const m = vi.hoisted(() => ({
  useSearchServices: vi.fn(),
  reorderMutate: vi.fn(),
  removeMutate: vi.fn(),
  updateMutate: vi.fn(),
  createMutate: vi.fn(),
  diagnoseMutate: vi.fn(),
}))
vi.mock('./useSearchServiceQueries', () => ({
  useSearchServices: m.useSearchServices,
  useReorderSearchServices: () => ({ mutate: m.reorderMutate, isPending: false }),
  useDeleteSearchService: () => ({ mutate: m.removeMutate, isPending: false }),
  useUpdateSearchService: () => ({ mutate: m.updateMutate, isPending: false }),
  useCreateSearchService: () => ({ mutate: m.createMutate, isPending: false }),
  useDiagnoseSearchService: () => ({ mutate: m.diagnoseMutate, isPending: false }),
}))

const PROTOCOLS: SearchProtocol[] = [
  { protocol: 'searxng_search', target: 'web', label: 'SearXNG', default_endpoint: 'http://127.0.0.1:8888/search', key_required: false, scraped: false },
  { protocol: 'duckduckgo_html_search', target: 'web', label: 'DuckDuckGo', default_endpoint: '', key_required: false, scraped: true },
  { protocol: 'github_code_search', target: 'code', label: 'GitHub 代码检索', default_endpoint: '', key_required: true, scraped: false },
  { protocol: 'grep_app', target: 'code', label: 'grep.app', default_endpoint: '', key_required: false, scraped: true },
]

const service = (over: Partial<SearchService> = {}): SearchService => ({
  id: 'w1',
  protocol: 'searxng_search',
  label: '本地 SearXNG',
  target: 'web',
  endpoint: 'http://127.0.0.1:8888/search',
  proxy: '',
  key_present: false,
  key_last4: '',
  enabled: true,
  position: 0,
  updated_at: '',
  ...over,
})

const SETUP: SearchSetup = {
  services: [
    service(),
    service({ id: 'w2', protocol: 'duckduckgo_html_search', label: 'DuckDuckGo', endpoint: '', enabled: false, position: 1 }),
    service({ id: 'c1', protocol: 'github_code_search', label: 'GitHub', target: 'code', endpoint: '', key_present: true, key_last4: 'abcd', position: 0 }),
  ],
  protocols: PROTOCOLS,
}

const idle = { isLoading: false, isError: false, error: null }

function renderCard(target: 'web' | 'code' = 'web', withConfirmHost = false) {
  return render(
    <>
      <SearchServices target={target} />
      {withConfirmHost && <ConfirmHost />}
    </>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  m.useSearchServices.mockReturnValue({ data: SETUP, ...idle, refetch: vi.fn() })
})

describe('SearchServices 列表与空态', () => {
  it('加载中与失败各有交代，重试交给 refetch', async () => {
    m.useSearchServices.mockReturnValue({ data: undefined, ...idle, isLoading: true, refetch: vi.fn() })
    renderCard()
    expect(screen.getByText('加载中…')).toBeTruthy()
    cleanup()

    const refetch = vi.fn()
    m.useSearchServices.mockReturnValue({ data: undefined, isLoading: false, isError: true, error: new Error('boom'), refetch })
    renderCard()
    expect(screen.getByRole('alert').textContent).toContain('boom')
    await userEvent.setup().click(screen.getByRole('button', { name: '重试' }))
    expect(refetch).toHaveBeenCalledTimes(1)
  })

  it('只列出当前检索对象的服务，顺位就是尝试的先后', () => {
    renderCard('web')
    expect(screen.getByRole('listitem', { name: '搜索服务 1：本地 SearXNG' })).toBeTruthy()
    expect(screen.getByRole('listitem', { name: '搜索服务 2：DuckDuckGo' })).toBeTruthy()
    expect(screen.queryByText(/GitHub/)).toBeNull()
  })

  it('换一个检索对象列的是另一组', () => {
    renderCard('code')
    expect(screen.getByRole('listitem', { name: '搜索服务 1：GitHub' })).toBeTruthy()
    expect(screen.queryByText('本地 SearXNG')).toBeNull()
  })

  it('没有接入时按检索对象说明缺什么', () => {
    m.useSearchServices.mockReturnValue({ data: { services: [], protocols: PROTOCOLS }, ...idle, refetch: vi.fn() })
    renderCard('web')
    expect(screen.getByText('还没有接入：web_search 不可用。')).toBeTruthy()
    cleanup()
    renderCard('code')
    expect(screen.getByText('还没有接入：code_search 不可用。点「添加」，填入 GitHub 令牌。')).toBeTruthy()
  })

  it('有协议清单才给「添加」，没有则无处添加', () => {
    renderCard()
    expect(screen.getByRole('button', { name: '添加' })).toBeTruthy()
    cleanup()
    m.useSearchServices.mockReturnValue({ data: { services: [], protocols: [] }, ...idle, refetch: vi.fn() })
    renderCard()
    expect(screen.queryByRole('button', { name: '添加' })).toBeNull()
  })
})

describe('SearchServices 行操作', () => {
  it('接入方式有标注：自建、免密钥、需令牌各按协议说明', () => {
    renderCard('web')
    expect(within(screen.getByRole('listitem', { name: '搜索服务 1：本地 SearXNG' })).getByText('自建')).toBeTruthy()
    expect(within(screen.getByRole('listitem', { name: '搜索服务 2：DuckDuckGo' })).getByText('免密钥')).toBeTruthy()
    cleanup()
    renderCard('code')
    expect(within(screen.getByRole('listitem', { name: '搜索服务 1：GitHub' })).getByText('需令牌')).toBeTruthy()
    // 已存密钥只露尾号
    expect(screen.getByText('密钥 ····abcd')).toBeTruthy()
  })

  it('首行没有上移、末行没有下移；中间行的上移交换本组先后、不动另一组的顺序', async () => {
    const user = userEvent.setup()
    renderCard('web')
    // 首行的上移、末行的下移禁用
    const row1 = screen.getByRole('listitem', { name: '搜索服务 1：本地 SearXNG' })
    const row2 = screen.getByRole('listitem', { name: '搜索服务 2：DuckDuckGo' })
    expect((within(row1).getByRole('button', { name: '上移' }) as HTMLButtonElement).disabled).toBe(true)
    expect((within(row2).getByRole('button', { name: '下移' }) as HTMLButtonElement).disabled).toBe(true)

    await user.click(within(row2).getByRole('button', { name: '上移' }))
    // 整体新顺序交给后端：本组交换，code 服务的位置原样保留
    expect(m.reorderMutate).toHaveBeenCalledWith(['w2', 'w1', 'c1'], expect.anything())
  })

  it('开关停用按服务现状上报草稿', async () => {
    const user = userEvent.setup()
    renderCard('web')
    await user.click(screen.getByRole('switch', { name: '停用 本地 SearXNG' }))
    expect(m.updateMutate).toHaveBeenCalledWith(
      { id: 'w1', draft: { protocol: 'searxng_search', endpoint: 'http://127.0.0.1:8888/search', proxy: '', enabled: false } },
      expect.anything(),
    )
  })

  it('测试把表单现状交给诊断，结果按性质说明', async () => {
    const user = userEvent.setup()
    m.diagnoseMutate.mockImplementation((_v, opts) => opts.onSuccess({ ok: true, duration_ms: 120, result_count: 5 }))
    renderCard('web')
    await user.click(within(screen.getByRole('listitem', { name: '搜索服务 1：本地 SearXNG' })).getByRole('button', { name: '测试' }))
    expect(m.diagnoseMutate).toHaveBeenCalledWith(
      { id: 'w1', protocol: 'searxng_search', endpoint: 'http://127.0.0.1:8888/search', proxy: '' },
      expect.anything(),
    )
    expect(screen.getByRole('status').textContent).toBe('通过 · 取回 5 条 · 120ms')
    cleanup()

    m.diagnoseMutate.mockImplementation((_v, opts) => opts.onSuccess({ ok: false, duration_ms: 30, failure: 'misconfigured', reason: 'JSON 输出没开' }))
    renderCard('web')
    await user.click(within(screen.getByRole('listitem', { name: '搜索服务 2：DuckDuckGo' })).getByRole('button', { name: '测试' }))
    expect(screen.getByRole('status').textContent).toBe('接入有误：JSON 输出没开')
  })

  it('删除先确认：取消不动手，确认才交给删除', async () => {
    const user = userEvent.setup()
    renderCard('web', true)
    await user.click(within(screen.getByRole('listitem', { name: '搜索服务 1：本地 SearXNG' })).getByRole('button', { name: '删除' }))
    expect(screen.getByRole('alertdialog').textContent).toContain('删除搜索服务「本地 SearXNG」？')

    await user.click(screen.getByRole('button', { name: '取消' }))
    expect(m.removeMutate).not.toHaveBeenCalled()

    await user.click(within(screen.getByRole('listitem', { name: '搜索服务 1：本地 SearXNG' })).getByRole('button', { name: '删除' }))
    await user.click(screen.getByRole('button', { name: '确认删除' }))
    expect(m.removeMutate).toHaveBeenCalledWith('w1', expect.anything())
  })
})

describe('SearchServices 编辑与新增', () => {
  it('编辑回填现状，保存按草稿交给更新（没动密钥不带 api_key）', async () => {
    const user = userEvent.setup()
    renderCard('web')
    await user.click(within(screen.getByRole('listitem', { name: '搜索服务 1：本地 SearXNG' })).getByRole('button', { name: '编辑' }))
    expect(screen.getByRole('region', { name: '编辑搜索服务' })).toBeTruthy()
    expect((screen.getByPlaceholderText('留空 = 官方地址') as HTMLInputElement).value).toBe('http://127.0.0.1:8888/search')

    await user.click(screen.getByRole('button', { name: '保存' }))
    expect(m.updateMutate).toHaveBeenCalledWith(
      {
        id: 'w1',
        draft: { protocol: 'searxng_search', endpoint: 'http://127.0.0.1:8888/search', proxy: '', api_key: undefined, clear_api_key: undefined, enabled: true },
      },
      expect.anything(),
    )
  })

  it('换协议后原协议的缺省地址不再适用，地址框回到新协议的缺省', async () => {
    const user = userEvent.setup()
    renderCard('web')
    await user.click(within(screen.getByRole('listitem', { name: '搜索服务 1：本地 SearXNG' })).getByRole('button', { name: '编辑' }))
    const protocolSelect = within(screen.getByRole('region', { name: '编辑搜索服务' })).getByRole('combobox')
    await user.selectOptions(protocolSelect, 'duckduckgo_html_search')
    // duckduckgo 没有官方地址，地址框清空回到「必须填」的占位
    expect((screen.getByRole('textbox', { name: '服务地址' }) as HTMLInputElement).value).toBe('')
    expect(screen.getByRole('textbox', { name: '服务地址' }).getAttribute('placeholder')).toBe('如 http://127.0.0.1:8888/search')
    // 已存密钥属于原来那家服务：没配密钥的服务换协议后进 rotating，不提示「不再使用」
    expect(screen.queryByText(/不再使用/)).toBeNull()
  })

  it('已存密钥的服务换协议：明说原来的密钥不再使用', async () => {
    const user = userEvent.setup()
    renderCard('code')
    await user.click(within(screen.getByRole('listitem', { name: '搜索服务 1：GitHub' })).getByRole('button', { name: '编辑' }))
    // 密钥只露尾号，不回显
    expect(screen.getByText('已配置 ····abcd')).toBeTruthy()
    const protocolSelect = within(screen.getByRole('region', { name: '编辑搜索服务' })).getByRole('combobox')
    await user.selectOptions(protocolSelect, 'grep_app')
    expect(screen.getByText(/原来的令牌不再使用/)).toBeTruthy()
  })

  it('添加从第一个协议起编草稿，保存交给新建', async () => {
    const user = userEvent.setup()
    renderCard('web')
    await user.click(screen.getByRole('button', { name: '添加' }))
    expect(screen.getByRole('region', { name: '添加搜索服务' })).toBeTruthy()
    // 协议下拉注明接入方式
    const options = within(screen.getByRole('region', { name: '添加搜索服务' })).getByRole('combobox').querySelectorAll('option')
    expect(Array.from(options).map((o) => o.textContent)).toEqual([
      'SearXNG（自建）',
      'DuckDuckGo（免密钥）',
    ])

    await user.click(screen.getByRole('button', { name: '保存' }))
    expect(m.createMutate).toHaveBeenCalledWith(
      { protocol: 'searxng_search', endpoint: '', proxy: '', api_key: undefined, clear_api_key: undefined, enabled: true },
      expect.anything(),
    )
  })

  it('取消编辑不产生任何写入', async () => {
    const user = userEvent.setup()
    renderCard('web')
    await user.click(screen.getByRole('button', { name: '添加' }))
    await user.click(screen.getByRole('button', { name: '取消' }))
    expect(screen.queryByRole('region', { name: '添加搜索服务' })).toBeNull()
    expect(m.createMutate).not.toHaveBeenCalled()
    expect(m.updateMutate).not.toHaveBeenCalled()
  })
})
