import { describe, expect, it, vi, beforeEach } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { AuditPage } from './AuditPage'
import { listAuditEvents, type AuditListResponse } from '@/api/audit'
import { actionLabel, changesText, inlineDetail, targetDisplay, targetLabel } from '@/features/audit/auditColumns'

vi.mock('@/api/audit')

const mList = listAuditEvents as unknown as ReturnType<typeof vi.fn>

const ACTION_ID = 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee'

function res(overrides: Partial<AuditListResponse> = {}): AuditListResponse {
  return {
    items: [
      {
        id: 7,
        actor: 'user:admin',
        action: 'task.create',
        target_kind: 'task',
        target_id: '11111111-2222-4333-8444-555555555555',
        metadata: { source: 'direct' },
        created_at: '2026-01-01T08:00:00Z',
      },
      {
        id: 6,
        actor: 'anonymous',
        action: 'auth.login_failed',
        target_kind: 'auth',
        target_id: 'root',
        metadata: null,
        created_at: '2026-01-01T07:00:00Z',
      },
      {
        id: 5,
        actor: 'user:admin',
        action: 'task.action_reject',
        target_kind: 'task',
        target_id: '11111111-2222-4333-8444-555555555555',
        metadata: { action_id: ACTION_ID, reason: '超出范围' },
        created_at: '2026-01-01T06:00:00Z',
      },
    ],
    total: 3,
    page: 1,
    size: 50,
    actions: ['auth.login', 'task.create'],
    ...overrides,
  }
}

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <MemoryRouter>
      <QueryClientProvider client={qc}>
        <AuditPage />
      </QueryClientProvider>
    </MemoryRouter>,
  )
}

describe('AuditPage', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mList.mockResolvedValue(res())
  })

  it('渲染标题、筛选栏与事件行；动作显示中文文案、metadata 就地展示', async () => {
    renderPage()
    expect(screen.getByRole('heading', { name: '操作' })).toBeTruthy()
    // 表格里的那一格（筛选下拉的选项同样写中文名）
    expect((await screen.findAllByText('创建任务')).some((el) => el.tagName !== 'OPTION')).toBe(true)
    expect(screen.getByText('登录失败')).toBeInTheDocument()
    expect(screen.getByText(/"source":\s*"direct"/)).toBeInTheDocument()
    // 动作下拉来自后端词表（与写入方同源）
    expect(screen.getByLabelText('按操作筛选')).toBeInTheDocument()
    const options = (screen.getByLabelText('按操作筛选') as HTMLSelectElement).options
    expect(options.length).toBe(3)
    // 下拉与表格同一套中文名，不露出代码
    expect([...options].every((o) => !o.text.includes('.'))).toBe(true)
  })

  it('翻页保留页数与操作选项，但不把上一页的事件标成新页序号', async () => {
    let finish!: () => void
    mList.mockResolvedValueOnce(res({ total: 101 })).mockReturnValueOnce(new Promise((resolve) => {
      finish = () => resolve(res({ page: 2, total: 101 }))
    }))
    renderPage()
    await screen.findByText('登录失败')
    fireEvent.click(screen.getByRole('button', { name: '下一页' }))
    await screen.findByText('2 / 3')
    expect(screen.getByRole('table')).toHaveAttribute('aria-busy', 'true')
    expect(screen.queryByText('登录失败')).not.toBeInTheDocument()
    expect(screen.getByRole('option', { name: '创建任务' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '上一页' })).toBeDisabled()
    finish()
    await screen.findByText('登录失败')
    expect(screen.getByText('51')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '上一页' })).toBeEnabled()
  })

  it('无附注的事件显示 —（不渲染空对象）', async () => {
    renderPage()
    await screen.findAllByText('创建任务')
    const dashes = screen.getAllByText('—')
    expect(dashes.length).toBeGreaterThan(0)
  })

  it('详情里的编号不在行内显示，人写的文字排在最前，悬停仍给完整内容', async () => {
    renderPage()
    const cell = await screen.findByText(/"reason":\s*"超出范围"/)
    expect(cell.textContent).toBe('{"reason":"超出范围"}')
    expect(cell.getAttribute('title')).toContain(`"action_id":"${ACTION_ID}"`)
    // 附注只有编号：行内与无附注一样写 —
    expect(inlineDetail({ task_id: ACTION_ID })).toBe('{}')
    expect(inlineDetail({ b: 'x', a: ACTION_ID, c: 3, d: true })).toBe('{"b":"x","c":3,"d":true}')
    // 后端按字母序输出：标题、批注这类文字提到最前，其余键保持原次序
    expect(inlineDetail({ cron: '0 4 * * *', enabled: false, task_count: 2, title: '夜间复扫' })).toBe(
      '{"title":"夜间复扫","cron":"0 4 * * *","enabled":false,"task_count":2}',
    )
    expect(inlineDetail({ note: '可以做', rule_code: 'H1', veto_action: false })).toBe('{"note":"可以做","rule_code":"H1","veto_action":false}')
    // 名称、批次、任务这类人写的文字同样排在最前
    expect(inlineDetail({ enabled: true, base_url: 'https://api.example.com', name: 'DeepSeek 官方', key_state: 'set' })).toBe(
      '{"name":"DeepSeek 官方","enabled":true,"base_url":"https://api.example.com","key_state":"set"}',
    )
    // 嵌套对象里的编号同样不显示：模型池的成员靠名称认
    expect(
      inlineDetail({
        members: [
          { provider_code: ACTION_ID, name: 'GLM', tier: 1 },
          { provider_code: 'deadbeef-0000-0000-0000-000000000000', tier: 2 },
        ],
      }),
    ).toBe('{"members":[{"name":"GLM","tier":1},{"tier":2}]}')
  })

  it('改了哪些字段写成一句话（字段: 之前 → 之后），摘要排在最前；悬停的完整内容仍是 JSON', () => {
    expect(changesText({ max_iterations: { from: 50, to: 200 } })).toBe('max_iterations: 50 → 200')
    // 名单逐项列出，空文字写成 ""，嵌套的照 JSON
    expect(
      changesText({
        skills: { from: [], to: ['bac'] },
        charter: { from: '', to: '章' },
        nested: { from: { host: 'a.local' }, to: null },
        enabled: { from: true, to: false },
      }),
    ).toBe('skills: [] → [bac]; charter: "" → 章; nested: {"host":"a.local"} → null; enabled: true → false')
    expect(inlineDetail({ changes: { max_iterations: { from: 50, to: 200 } } })).toBe('{"changes":"max_iterations: 50 → 200"}')
    // 摘要排在最前：认得出处置的是哪一条发现
    expect(inlineDetail({ changes: { status: { from: 'open', to: 'confirmed' } }, seq: 7, summary: '登录接口未鉴权' })).toBe(
      '{"summary":"登录接口未鉴权","changes":"status: open → confirmed","seq":7}',
    )
  })

  it('搜索服务的新顺序在行内按协议依次列出；对一组资源整体做的操作，目标显示「全部」', () => {
    expect(
      inlineDetail({
        order: [
          { protocol: 'searxng_search', endpoint: 'http://127.0.0.1:8888/search' },
          { protocol: 'tavily_search', endpoint: 'https://api.tavily.com/search' },
        ],
      }),
    ).toBe('{"order":"searxng_search → tavily_search"}')
    expect(targetDisplay('search_service', 'all')).toBe('全部')
    expect(targetDisplay('corpus', 'all')).toBe('全部')
  })

  it('审批规则与通用约束在目标列显示永久编号（详情里记的 code），行内详情不再重复它；没记编号的旧事件照旧显示内部编号', () => {
    const id = '11111111-2222-4333-8444-555555555555'
    expect(targetDisplay('approval_rule', id, { code: 'H1', name: '删除系统或主目录' })).toBe('H1')
    expect(targetDisplay('constraint', id, { code: 'C12', body: '不得删除数据' })).toBe('C12')
    expect(targetDisplay('approval_rule', id, { name: '旧事件没记编号' })).toBe(id)
    // 只有这两类认永久编号
    expect(targetDisplay('task', id, { code: 'H1' })).toBe(id)
    expect(inlineDetail({ name: '删除系统或主目录', code: 'H1', enabled: false }, ['code'])).toBe('{"name":"删除系统或主目录","enabled":false}')
    expect(inlineDetail({ name: '删除系统或主目录', code: 'H1' })).toBe('{"name":"删除系统或主目录","code":"H1"}')
  })

  it.each([
    ['task.goal_change', '调整目标'],
    ['task.goal_append', '追加要求'],
    ['task.action_assign', '指派动作'],
    ['task.action_reject', '否决动作'],
    ['schedule.set', '保存定时模板'],
    ['schedule.delete', '删除定时模板'],
    ['conversation.delete', '删除会话'],
    ['provider.set', '保存对话模型'],
    ['provider.delete', '删除对话模型'],
    ['model_pool.set', '保存模型池'],
    ['model_pool.clear', '清空模型池'],
    ['retrieval_model.set', '保存检索模型'],
    ['retrieval_model.key_clear', '清除检索密钥'],
    ['search_service.set', '保存搜索服务'],
    ['search_service.delete', '删除搜索服务'],
    ['search_service.reorder', '调整搜索顺序'],
    ['approval_rule.restore', '恢复内置规则'],
    ['agent.set', '保存智能体配置'],
    ['agent.reset', '智能体恢复出厂'],
    ['scenario.set', '保存场景'],
    ['scenario.delete', '删除场景'],
    ['scenario.reset', '场景恢复出厂'],
    ['scenario.restore', '恢复内置场景'],
    ['skill.set', '保存技能'],
    ['skill.delete', '删除技能'],
    ['skill.reset', '技能恢复出厂'],
    ['skill.restore', '恢复内置技能'],
    ['skill.assign', '调整技能装配'],
    ['tool.assign', '调整工具装配'],
    ['settings.set', '保存系统设置'],
    ['settings.reset', '设置恢复出厂'],
    ['finding.set', '处置发现'],
    ['corpus.set', '保存知识条目'],
    ['corpus.delete', '删除知识条目'],
    ['corpus.import', '导入知识库'],
    ['workspace_file.create', '新建工作空间文件'],
    ['workspace_file.set', '写入工作空间文件'],
    ['workspace_file.delete', '删除工作空间文件'],
    ['workspace_dir.create', '新建工作空间目录'],
  ])('人对任务、定时模板、对话、模型与密钥、出厂内容、知识库、工作空间的操作 %s 显示中文名', (code, label) => {
    expect(actionLabel(code)).toBe(label)
  })

  it('定时模板、对话、模型与密钥、出厂内容、发现、知识库、工作空间这几类目标显示中文名', () => {
    expect(targetLabel('schedule')).toBe('定时模板')
    expect(targetLabel('conversation')).toBe('会话')
    expect(targetLabel('provider')).toBe('对话模型')
    expect(targetLabel('model_pool')).toBe('模型池')
    expect(targetLabel('retrieval_model')).toBe('检索模型')
    expect(targetLabel('search_service')).toBe('搜索服务')
    expect(targetLabel('workspace_file')).toBe('工作空间文件')
    expect(targetLabel('workspace_dir')).toBe('工作空间目录')
    expect(targetLabel('agent')).toBe('智能体')
    expect(targetLabel('scenario')).toBe('场景')
    expect(targetLabel('skill')).toBe('技能')
    expect(targetLabel('tool')).toBe('工具')
    expect(targetLabel('settings')).toBe('系统设置')
    expect(targetLabel('finding')).toBe('发现')
    expect(targetLabel('corpus')).toBe('知识库')
  })

  it('工作空间的路径在目标列只显示任务目录下的部分，放不下的留结尾；别的目标原样显示，悬停都是完整的', () => {
    const asg = '11111111-1111-4111-8111-111111111111'
    const task = '22222222-2222-4222-8222-222222222222'
    expect(targetDisplay('workspace_file', `${asg}/${task}/out/report.md`)).toBe('…/out/report.md')
    expect(targetDisplay('workspace_file', `${asg}/${task}/audit-probe/`)).toBe('…/audit-probe/')
    expect(targetDisplay('workspace_file', `${asg}/${task}/`)).toBe('…2-4222-8222-222222222222/') // 任务目录本身：留结尾
    expect(targetDisplay('workspace_file', `${asg}/`)).toBe('…1-4111-8111-111111111111/') // 批次目录本身：留结尾
    expect(targetDisplay('workspace_file', 'scratch/notes.txt')).toBe('scratch/notes.txt')
    // 任务目录下的部分也太长时同样留结尾，连省略号不超过一行放得下的 26 个字符
    const long = targetDisplay('workspace_file', `${asg}/${task}/out/evidence/2026-12-15_scan-output_phase-2_subdir/report-final.md`)
    expect(long).toBe('…-2_subdir/report-final.md')
    expect(long.length).toBeLessThanOrEqual(26)
    expect(targetDisplay('provider', 'audit-probe')).toBe('audit-probe')
    expect(targetDisplay('task', asg)).toBe(asg)
    // 目录与文件同一个写法
    expect(targetDisplay('workspace_dir', `${asg}/${task}/out/evidence/`)).toBe('…/out/evidence/')
  })
})
