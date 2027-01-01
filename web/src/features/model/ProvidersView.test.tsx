import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ProvidersView } from './ProvidersView'
import { listProviders, saveProvider, deleteProvider, diagnoseProvider } from '@/api/models'
import type { Diagnosis, ProviderConfig } from '@/api/types'
import { DEFAULT_CONTEXT_WINDOW, DEFAULT_MAX_TOKENS } from './providerRules'
import { useToastStore } from '@/components/ui/toast'

vi.mock('@/api/models', () => ({
  listProviders: vi.fn(),
  saveProvider: vi.fn(),
  deleteProvider: vi.fn(),
  // 编辑面板里的测试连接与拉取模型列表，mock 掉避免真发请求。
  diagnoseProvider: vi.fn(),
  listProviderModels: vi.fn(),
}))

const mList = listProviders as unknown as ReturnType<typeof vi.fn>
const mSave = vi.mocked(saveProvider)
const mDelete = deleteProvider as unknown as ReturnType<typeof vi.fn>
const mDiagnose = diagnoseProvider as unknown as ReturnType<typeof vi.fn>

function prov(o: Partial<ProviderConfig> = {}): ProviderConfig {
  return {
    code: 'deepseek',
    display_name: o.code ?? 'deepseek', // 列表按显示名称展示；测试里与 code 同名便于定位
    type: 'openai_chat_completions',
    base_url: 'https://api.deepseek.com',
    default_model: 'deepseek-chat',
    key_present: true,
    key_last4: '1234',
    max_tokens: DEFAULT_MAX_TOKENS,
    reasoning_effort: '',
    auth_scheme: 'bearer',
    output_limit_param: 'max_tokens',
    supports_tools: true,
    supports_vision: false,
    context_window: DEFAULT_CONTEXT_WINDOW,
    concurrency: 4,
    description: '',
    sort_order: 0,
    enabled: true,
    ...o,
  }
}

function renderView() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <ProvidersView />
    </QueryClientProvider>,
  )
}

// 点行 → 该行下方下拉展开编辑面板（无弹窗）。
async function openEdit(o: Partial<ProviderConfig> = {}) {
  mList.mockResolvedValue([prov(o)])
  renderView()
  await userEvent.click(await screen.findByRole('button', { name: /^deepseek/ }))
}

describe('ProvidersView（对话模型分区，行内下拉展开编辑）', () => {
  beforeEach(() => {
    mList.mockReset()
    mSave.mockReset()
    mDelete.mockReset()
  })
  // 个别用例为了断言「没走原生弹窗」把 window.alert / confirm 换成了 spy：用完恢复，不然后面的
  // 用例里 confirm 永远回 true、alert 永远不弹，顺序一变结果就跟着变。
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('挂载拉取全量 provider，表格行渲染 code/协议/模型', async () => {
    mList.mockResolvedValue([prov(), prov({ code: 'qwen', default_model: 'qwen-plus' })])
    renderView()
    expect(await screen.findByText('deepseek')).toBeTruthy()
    expect(await screen.findByText('qwen')).toBeTruthy()
    // 分区头：标题 + 新建入口
    expect(screen.getByText('对话模型')).toBeTruthy()
    expect(screen.getByRole('button', { name: '新建' })).toBeTruthy()
    // 未展开时无编辑表单
    expect(screen.queryByLabelText('描述')).toBeNull()
  })

  it('搜索框按标识键/模型名过滤列表', async () => {
    mList.mockResolvedValue([prov(), prov({ code: 'qwen', default_model: 'qwen-plus' })])
    renderView()
    await screen.findByText('qwen')
    await userEvent.type(screen.getByLabelText('搜索 provider'), 'qwen')
    expect(screen.queryByText('deepseek')).toBeNull()
    expect(screen.getByText('qwen')).toBeTruthy()
  })

  it('搜索不匹配正在编辑的行时，仍能确认切换或继续编辑原草稿', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValue([prov(), prov({ code: 'qwen', default_model: 'qwen-plus' })])
    renderView()
    await user.click(await screen.findByRole('button', { name: /^deepseek/ }))
    await user.type(screen.getByLabelText('描述'), '原草稿')
    await user.type(screen.getByLabelText('搜索 provider'), 'qwen')
    await user.click(screen.getByRole('button', { name: /^qwen/ }))
    await user.click(screen.getByRole('button', { name: '继续编辑' }))
    expect(screen.getByLabelText('描述')).toHaveValue('原草稿')
    await user.click(screen.getByRole('button', { name: /^qwen/ }))
    await user.click(screen.getByRole('button', { name: '丢弃并切换' }))
    expect(screen.getByRole('heading', { name: '编辑 qwen' })).toBeInTheDocument()
    expect(screen.queryByText('deepseek')).toBeNull()
  })

  it('删除另一行失败只提示该行错误，不覆盖编辑中的草稿', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValue([prov(), prov({ code: 'qwen' })])
    mDelete.mockRejectedValue(new Error('仍在模型池中'))
    renderView()
    await user.click(await screen.findByRole('button', { name: /^deepseek/ }))
    await user.type(screen.getByLabelText('描述'), '原草稿')
    await user.click(screen.getByLabelText('删除 provider qwen'))
    await user.click(screen.getByLabelText('确认删除 qwen'))
    await waitFor(() => expect(mDelete).toHaveBeenCalledWith('qwen'))
    expect(screen.getByLabelText('描述')).toHaveValue('原草稿')
    expect(screen.getByRole('heading', { name: '编辑 deepseek' })).toBeInTheDocument()
    expect(useToastStore.getState().items.some((t) => t.message.includes('仍在模型池中'))).toBe(true)
  })

  it('点行在下拉展开的编辑面板渲染单页表单（连接与能力同屏），再点行收起', async () => {
    mList.mockResolvedValue([prov()])
    renderView()
    await userEvent.click(await screen.findByRole('button', { name: /^deepseek/ }))
    // 无需分页，base_url（连接组）与 context_window（能力组）同屏。
    expect(await screen.findByDisplayValue('https://api.deepseek.com')).toBeTruthy()
    expect(screen.getByDisplayValue(String(DEFAULT_CONTEXT_WINDOW))).toBeTruthy()
    // 展开行 chevron 转 down（aria-expanded=true）
    expect(screen.getByRole('button', { name: /^deepseek/ }).getAttribute('aria-expanded')).toBe('true')
    // 再点行头 → 收起
    await userEvent.click(screen.getByRole('button', { name: /^deepseek/ }))
    await waitFor(() => expect(screen.queryByLabelText('描述')).toBeNull())
  })

  it('新建：列表顶部下拉展开空白表单，标识符自动生成（无输入框）；必填未齐保存禁用', async () => {
    mList.mockResolvedValue([prov()])
    renderView()
    await screen.findByText('deepseek')
    await userEvent.click(screen.getByRole('button', { name: '新建' }))
    expect(await screen.findByRole('heading', { name: '新建 provider' })).toBeTruthy()
    // 标识符不在 UI 出现（后端生成 UUID）；创建态无输入框
    expect(screen.queryByText('标识符')).toBeNull()
    expect(screen.getByRole('button', { name: '保存' })).toBeDisabled()
  })

  it('未改动保存禁用；改动后出现未保存徽章、重置与可用的保存', async () => {
    await openEdit()
    const save = screen.getByRole('button', { name: '保存' })
    expect(save).toBeDisabled()
    await userEvent.type(screen.getByLabelText('描述'), '主力模型')
    expect(await screen.findByText('未保存')).toBeTruthy()
    expect(screen.getByRole('button', { name: '重置' })).toBeTruthy()
    expect(save).toBeEnabled()
  })

  it('重置放弃草稿恢复原值，未保存徽章消失', async () => {
    await openEdit()
    await userEvent.type(screen.getByLabelText('描述'), '临时改动')
    await userEvent.click(screen.getByRole('button', { name: '重置' }))
    expect(screen.queryByText('未保存')).toBeNull()
    expect((screen.getByLabelText('描述') as HTMLInputElement).value).toBe('')
  })

  it('dirty 时收起被拦截：确认条出现，丢弃后才收起', async () => {
    await openEdit()
    await userEvent.type(screen.getByLabelText('描述'), '改动')
    await userEvent.click(screen.getByRole('button', { name: /^deepseek/ })) // 点行头收起
    expect(await screen.findByText(/收起将丢弃这些更改/)).toBeTruthy()
    expect(screen.getByLabelText('描述')).toBeTruthy() // 面板仍在
    await userEvent.click(screen.getByRole('button', { name: '丢弃并收起' }))
    await waitFor(() => expect(screen.queryByLabelText('描述')).toBeNull())
  })

  it('dirty 时点其他行被拦截：丢弃并切换后才展开目标行', async () => {
    mList.mockResolvedValue([prov(), prov({ code: 'qwen', default_model: 'qwen-plus' })])
    renderView()
    await userEvent.click(await screen.findByRole('button', { name: /^deepseek/ }))
    await userEvent.type(await screen.findByLabelText('描述'), '改动')
    await userEvent.click(screen.getByRole('button', { name: /^qwen/ }))
    expect(await screen.findByText(/切换到其他行将丢弃这些更改/)).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: '丢弃并切换' }))
    // deepseek 面板收起（aria-expanded=false），qwen 行处于展开态
    await waitFor(() =>
      expect(screen.getByRole('button', { name: /^deepseek/ }).getAttribute('aria-expanded')).toBe('false'),
    )
    expect(screen.getByRole('button', { name: /^qwen/ }).getAttribute('aria-expanded')).toBe('true')
  })

  it('保存中锁住整份草稿，不能再输入或重复提交，成功才收起', async () => {
    const user = userEvent.setup()
    let finish!: (saved: Awaited<ReturnType<typeof saveProvider>>) => void
    mSave.mockReturnValue(new Promise((resolve) => (finish = resolve)))
    await openEdit()
    await user.click(screen.getByRole('button', { name: '更换密钥' }))
    const description = screen.getByRole('textbox', { name: '描述' })
    await user.type(description, '提交稿')
    // 不等请求开始的异步通知；按下保存就应锁住输入，避免连击重复提交。
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    expect(description).toBeDisabled()
    const saving = screen.getByRole('button', { name: '保存中…' })
    await user.type(description, '后续输入')
    expect(description).toHaveValue('提交稿')
    const editor = within(screen.getByRole('group', { name: '编辑 deepseek' }))
    for (const role of ['radio', 'textbox', 'combobox', 'spinbutton', 'switch', 'button']) {
      for (const control of editor.getAllByRole(role)) expect(control).toBeDisabled()
    }
    expect(editor.getByLabelText(/API Key/)).toBeDisabled()
    await user.click(saving)
    expect(mSave).toHaveBeenCalledOnce()
    expect(mSave).toHaveBeenCalledWith(expect.objectContaining({ description: '提交稿' }), false)
    finish({ provider: prov({ description: '提交稿' }) })
    await waitFor(() => expect(description).not.toBeInTheDocument())
  })

  it('保存中不接受切换或收起，失败后保留提交稿并允许修改重试', async () => {
    const user = userEvent.setup()
    let fail!: (error: Error) => void
    mSave.mockReturnValueOnce(new Promise((_, reject) => (fail = reject)))
    mList.mockResolvedValue([prov(), prov({ code: 'qwen' })])
    renderView()
    await user.click(await screen.findByRole('button', { name: /^deepseek/ }))
    const description = screen.getByRole('textbox', { name: '描述' })
    await user.type(description, '提交稿')
    const other = screen.getByRole('button', { name: /^qwen/ })
    await user.click(other)
    expect(screen.getByRole('button', { name: '丢弃并切换' })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: '保存' }))
    await screen.findByRole('button', { name: '保存中…' })
    expect(screen.queryByRole('button', { name: '丢弃并切换' })).not.toBeInTheDocument()
    expect(other).toBeDisabled()
    expect(screen.getByRole('button', { name: /^deepseek/ })).toBeDisabled()
    expect(screen.getByRole('button', { name: '新建' })).toBeDisabled()
    await user.keyboard('{Escape}')
    await user.click(screen.getByRole('heading', { name: '对话模型' }))
    expect(screen.queryByRole('button', { name: /丢弃/ })).not.toBeInTheDocument()
    fail(new Error('保存未完成'))
    expect(await screen.findByText('保存未完成')).toBeInTheDocument()
    expect(other).toBeEnabled()
    await user.type(description, '补充')
    expect(description).toHaveValue('提交稿补充')
    expect(screen.getByRole('button', { name: '保存' })).toBeEnabled()
  })

  it('保存前发起的测试连接在保存中返回，不再回填提交稿', async () => {
    const user = userEvent.setup()
    let diagnose!: (result: Diagnosis) => void
    mDiagnose.mockReturnValueOnce(new Promise((resolve) => (diagnose = resolve)))
    let finish!: (saved: Awaited<ReturnType<typeof saveProvider>>) => void
    mSave.mockReturnValueOnce(new Promise((resolve) => (finish = resolve)))
    await openEdit()
    await user.type(screen.getByRole('textbox', { name: '描述' }), '提交稿')
    await user.click(screen.getByRole('button', { name: '测试连接' }))
    await user.click(screen.getByRole('button', { name: '保存' }))
    await screen.findByRole('button', { name: '保存中…' })
    diagnose({
      ok: true, steps: [], base_url: prov().base_url,
      profile: { auth_scheme: 'x-api-key', output_limit_param: 'max_completion_tokens' },
    })
    await screen.findByRole('button', { name: '测试连接' })
    expect(screen.getByLabelText(/鉴权方式/)).toHaveValue('bearer')
    expect(screen.getByLabelText(/输出上限字段/)).toHaveValue('max_tokens')
    finish({ provider: prov() })
    await waitFor(() => expect(screen.queryByLabelText('描述')).not.toBeInTheDocument())
  })

  it('保存成功后收起面板回到列表，行头用重拉结果刷新（key_present 等服务端字段）', async () => {
    // 首拉 key_present=false（行头密钥告警点），保存 invalidate 重拉后变 true。
    mList.mockResolvedValueOnce([prov({ key_present: false })]).mockResolvedValueOnce([prov({ key_present: true })])
    mSave.mockResolvedValue({ provider: prov({ key_present: true }) })
    renderView()
    await userEvent.click(await screen.findByRole('button', { name: /deepseek/, expanded: false }))
    expect(await screen.findByLabelText('密钥未注入')).toBeTruthy()
    await userEvent.type(screen.getByLabelText('描述'), 'x')
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(mSave).toHaveBeenCalled())
    // 面板收起；行头密钥告警随重拉消失
    await waitFor(() => expect(screen.queryByLabelText('描述')).toBeNull())
    expect(screen.getByRole('button', { name: /^deepseek/ }).getAttribute('aria-expanded')).toBe('false')
    await waitFor(() => expect(screen.queryByLabelText('密钥未注入')).toBeNull())
  })

  it('同一账号上限不一致：保存成功并当场提示（哪一行、各是多少），不拦住保存', async () => {
    mList.mockResolvedValue([prov()])
    mSave.mockResolvedValue({
      provider: prov({ concurrency: 8 }),
      warning: '同一账号的 同账号另一个（4） 填的账号并发上限与本行不同（本行 8）',
    })
    useToastStore.getState().items.length = 0
    renderView()
    await userEvent.click(await screen.findByRole('button', { name: /^deepseek/ }))
    await userEvent.type(screen.getByLabelText('描述'), 'x')
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    // 保存照常完成（面板收起），提示带原样原因
    await waitFor(() => expect(screen.queryByLabelText('描述')).toBeNull())
    expect(useToastStore.getState().items.some((t) => t.message.includes('本行 8'))).toBe(true)
  })

  it('点别处收起编辑面板：页面空白、面板空白处都算，面板内容与其他控件不算；有未保存更改时先确认', async () => {
    mList.mockResolvedValue([prov()])
    renderView()
    await screen.findByText('deepseek')
    const outside = document.createElement('div')
    document.body.appendChild(outside)
    const open = async () => {
      await userEvent.click(screen.getByRole('button', { name: '新建' }))
      expect(await screen.findByText('新建 provider')).toBeTruthy()
    }
    const closed = () => waitFor(() => expect(screen.queryByText('新建 provider')).toBeNull())

    await open()
    await userEvent.click(outside)
    await closed()

    // 面板内容（标题文字、表单说明）不算别处
    await open()
    await userEvent.click(screen.getByText('新建 provider'))
    await userEvent.click(screen.getByText('连接'))
    expect(screen.getByText('新建 provider')).toBeTruthy()
    // 面板自身的空白布局层算别处
    const surface = screen.getByText('新建 provider').closest('[data-editor-surface]')!.parentElement!
    expect(surface.hasAttribute('data-editor-surface')).toBe(true)
    await userEvent.click(surface)
    await closed()

    // 有改动：点别处先出确认条
    await open()
    await userEvent.click(await screen.findByRole('radio', { name: 'OpenAI Chat Completions' }))
    await userEvent.click(outside)
    expect(await screen.findByText(/有未保存更改——收起将丢弃这些更改/)).toBeTruthy()
    expect(screen.getByText('新建 provider')).toBeTruthy()
    outside.remove()
  })

  it('取消按钮与 Esc 都回到列表', async () => {
    mList.mockResolvedValue([prov()])
    renderView()
    await screen.findByText('deepseek')
    await userEvent.click(screen.getByRole('button', { name: '新建' }))
    await userEvent.click(await screen.findByRole('button', { name: '取消' }))
    await waitFor(() => expect(screen.queryByText('新建 provider')).toBeNull())

    // 焦点不在面板里（刚点完行头）也生效
    await userEvent.click(screen.getByRole('button', { name: /^deepseek/ }))
    expect(await screen.findByLabelText('描述')).toBeTruthy()
    await userEvent.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByLabelText('描述')).toBeNull())
  })

  it('保存失败在面板内回显错误（无 window.alert）', async () => {
    const alertSpy = vi.spyOn(window, 'alert').mockImplementation(() => {})
    await openEdit()
    mSave.mockRejectedValue(new Error('code 已存在'))
    await userEvent.type(screen.getByLabelText('描述'), 'x')
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    expect(await screen.findByText('code 已存在')).toBeTruthy()
    expect(alertSpy).not.toHaveBeenCalled()
  })

  it('行级删除两段式确认：垃圾桶首击亮确认，再击才真正删除并收起', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockImplementation(() => true)
    await openEdit()
    mDelete.mockResolvedValue(undefined)
    await userEvent.click(screen.getByLabelText('删除 provider deepseek'))
    expect(mDelete).not.toHaveBeenCalled()
    await userEvent.click(await screen.findByLabelText('确认删除 deepseek'))
    await waitFor(() => expect(mDelete).toHaveBeenCalledWith('deepseek'))
    expect(confirmSpy).not.toHaveBeenCalled()
    await waitFor(() => expect(screen.queryByLabelText('描述')).toBeNull())
  })

  it('未展开行也可直接行级删除', async () => {
    mList.mockResolvedValue([prov()])
    mDelete.mockResolvedValue(undefined)
    renderView()
    await screen.findByText('deepseek')
    await userEvent.click(screen.getByLabelText('删除 provider deepseek'))
    await userEvent.click(await screen.findByLabelText('确认删除 deepseek'))
    await waitFor(() => expect(mDelete).toHaveBeenCalledWith('deepseek'))
  })

  it('测试连接缺前置时点击即给原因（不禁用按钮静默拦截）', async () => {
    mList.mockResolvedValue([prov()])
    renderView()
    await screen.findByText('deepseek')
    await userEvent.click(screen.getByRole('button', { name: '新建' }))
    await userEvent.click(await screen.findByRole('radio', { name: 'OpenAI Chat Completions' }))
    await userEvent.click(await screen.findByRole('button', { name: /测试连接/ }))
    expect(await screen.findByText('请先填写完整的 Base URL')).toBeTruthy()
    expect(mSave).not.toHaveBeenCalled()
  })

  it('测试后保存：面板收起，再展开时测试从头开始（不带旧结果）', async () => {
    mDiagnose.mockResolvedValue({
      ok: true, base_url: 'https://api.deepseek.com',
      profile: { auth_scheme: 'bearer', output_limit_param: 'max_tokens' },
      steps: [{ key: 'endpoint', status: 'ok', detail: '' }],
    })
    await openEdit({ updated_at: 't1' })
    await userEvent.click(await screen.findByRole('button', { name: /更换密钥/ }))
    await userEvent.type(screen.getByPlaceholderText('粘贴新密钥…'), 'sk-new')
    await userEvent.click(screen.getByRole('button', { name: /测试连接/ }))
    expect(await screen.findByText('配置可用')).toBeTruthy()

    mSave.mockResolvedValue({ provider: prov({ updated_at: 't2', key_last4: '-new' }) })
    await userEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(mSave).toHaveBeenCalled())
    await waitFor(() => expect(screen.queryByText('配置可用')).toBeNull())
    await userEvent.click(screen.getByRole('button', { name: /^deepseek/ }))
    expect(await screen.findByRole('button', { name: /测试连接/ })).toBeTruthy()
    expect(screen.queryByText('配置可用')).toBeNull()
    expect(screen.queryByText(/配置已改动/)).toBeNull()
  })

  it('加载失败显示错误并提供重试', async () => {
    mList.mockRejectedValue(new Error('boom'))
    renderView()
    expect(await screen.findByText(/boom/)).toBeTruthy()
    mList.mockResolvedValue([prov()])
    await userEvent.click(screen.getByRole('button', { name: '重试' }))
    expect(await screen.findByText('deepseek')).toBeTruthy()
  })

  it('编辑已有密钥的 provider：默认收起展示脱敏尾号 + 更换密钥入口', async () => {
    await openEdit({ key_present: true, key_last4: '9f2c' })
    expect(await screen.findByText(/9f2c/)).toBeTruthy()
    expect(screen.getByText('更换密钥')).toBeTruthy()
  })

  // 密钥只有前端填写这一种来源：没有回落环境变量的入口。
  it('已设置密钥的编辑面板只提供更换密钥，没有回落环境变量的入口', async () => {
    await openEdit({ key_present: true, key_last4: '9f2c' })
    await screen.findByText('编辑 deepseek')
    expect(screen.queryByText(/环境变量/)).toBeNull()
    expect(screen.getByText('更换密钥')).toBeTruthy()
  })

  // 「新建」与切换到其它行同一口径：有未保存更改时先确认，不静默丢弃。
  it('dirty 时点新建被拦截：确认后才打开空白表单', async () => {
    await openEdit()
    await userEvent.type(screen.getByLabelText('描述'), '改动')
    await userEvent.click(screen.getByRole('button', { name: '新建' }))
    expect(await screen.findByText(/切换到其他行将丢弃这些更改/)).toBeTruthy()
    expect((screen.getByLabelText('描述') as HTMLInputElement).value).toBe('改动')
  })

  it('能力标志为开关控件（Switch role=switch），切换即改草稿', async () => {
    await openEdit()
    const vision = screen.getByRole('switch', { name: '支持视觉' })
    expect(vision.getAttribute('data-state')).toBe('unchecked')
    await userEvent.click(vision)
    expect(vision.getAttribute('data-state')).toBe('checked')
    expect(await screen.findByText('未保存')).toBeTruthy()
  })
})
