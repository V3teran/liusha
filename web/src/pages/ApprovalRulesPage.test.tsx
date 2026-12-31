import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ApprovalRulesPage } from './ApprovalRulesPage'
import {
  batchApprovalRules,
  createApprovalRule,
  getApprovalCatalog,
  listApprovalRules,
  restoreApprovalRule,
  updateApprovalRule,
  type ApprovalRule,
  type OperationSpec,
} from '@/api/governance'

vi.mock('@/api/governance', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/api/governance')>()),
  listApprovalRules: vi.fn(),
  getApprovalCatalog: vi.fn(),
  createApprovalRule: vi.fn(),
  updateApprovalRule: vi.fn(),
  deleteApprovalRule: vi.fn(),
  restoreApprovalRule: vi.fn(),
  batchApprovalRules: vi.fn(),
}))
vi.mock('@/api/config', () => ({ listScenarios: vi.fn(async () => []) }))
vi.mock('@/components/ui/confirm', () => ({ confirmAction: vi.fn().mockResolvedValue(true) }))

const mList = listApprovalRules as unknown as ReturnType<typeof vi.fn>
const mCatalog = getApprovalCatalog as unknown as ReturnType<typeof vi.fn>
const mCreate = createApprovalRule as unknown as ReturnType<typeof vi.fn>
const mUpdate = updateApprovalRule as unknown as ReturnType<typeof vi.fn>
const mRestore = restoreApprovalRule as unknown as ReturnType<typeof vi.fn>
const mBatch = batchApprovalRules as unknown as ReturnType<typeof vi.fn>

const CATALOG: OperationSpec[] = [
  {
    tool: 'http_request',
    fields: [
      { name: 'body', description: '请求体' },
      { name: 'method', description: '请求方法', values: ['GET', 'POST', 'DELETE'] },
      { name: 'url', description: '请求地址' },
    ],
  },
  { tool: 'command_run', fields: [{ name: 'command', description: '要执行的命令' }] },
]

function rule(over: Partial<ApprovalRule> = {}): ApprovalRule {
  return {
    id: 'r-1',
    code: 'H1',
    name: '关机或重启',
    description: '关机、重启：机器上正在跑的一切都会中断。',
    triggers: [{ tool: 'command_run', conditions: [{ field: 'command', match: 'regex', values: ['shutdown', 'reboot'] }] }],
    scenarios: null,
    enabled: true,
    builtin: true,
    modified: false,
    deleted: false,
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-01T00:00:00Z',
    ...over,
  }
}

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <ApprovalRulesPage />
    </QueryClientProvider>,
  )
}

describe('ApprovalRulesPage', () => {
  beforeEach(() => {
    mList.mockReset()
    mCatalog.mockReset().mockResolvedValue(CATALOG)
    mCreate.mockReset().mockResolvedValue(rule({ id: 'r-new', code: 'H9', builtin: false }))
    mUpdate.mockReset().mockResolvedValue(rule())
    mRestore.mockReset().mockResolvedValue(undefined)
    mBatch.mockReset().mockResolvedValue(2)
  })

  it('批量：勾了几条才出现操作栏；全选勾上全部未删除的规则，再点一次取消；启用、删除各一次请求带上所选的 ID', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValue([
      rule({ enabled: false }),
      rule({ id: 'r-2', code: 'H2', name: '清空防火墙', enabled: false }),
      rule({ id: 'r-3', code: 'H3', name: '自建', builtin: false }),
      rule({ id: 'r-4', code: 'H4', name: '删掉的', deleted: true }),
    ])
    renderPage()
    await screen.findByRole('article', { name: '审批规则 H1' })
    expect(screen.queryByRole('toolbar', { name: '批量操作' })).toBeNull()
    const bar = () => screen.getByRole('toolbar', { name: '批量操作' })

    const selectAll = screen.getByRole('checkbox', { name: '全选' })
    await user.click(selectAll)
    expect(screen.getByText('已选 3 条')).toBeInTheDocument()
    await user.click(selectAll)
    expect(screen.queryByText(/已选/)).toBeNull()

    await user.click(screen.getByRole('checkbox', { name: '选中 H1' }))
    await user.click(screen.getByRole('checkbox', { name: '选中 H2' }))
    expect(selectAll).toHaveProperty('indeterminate', true)
    await user.click(within(bar()).getByRole('button', { name: '启用' }))
    await waitFor(() => expect(mBatch).toHaveBeenCalledWith(['r-1', 'r-2'], 'enable'))
    await waitFor(() => expect(screen.queryByText(/已选/)).toBeNull())

    await user.click(selectAll)
    await user.click(within(bar()).getByRole('button', { name: '删除' }))
    await waitFor(() => expect(mBatch).toHaveBeenLastCalledWith(['r-1', 'r-2', 'r-3'], 'delete'))
  })

  it('列表：内置规则标「内置」，改过的再标「已自定义」；触发条件读成一行；删除的内置规则单列，可恢复', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValue([
      rule(),
      rule({
        id: 'r-2',
        code: 'H2',
        name: '删库删表',
        modified: true,
        triggers: [
          { conditions: [{ match: 'regex', values: ['(?i)drop table'] }] },
          { tool: 'http_request', conditions: [{ field: 'method', match: 'is', values: ['DELETE'] }] },
        ],
      }),
      rule({ id: 'r-3', code: 'H3', name: '自建规则', builtin: false, triggers: [{ tool: 'web_fetch' }] }),
      rule({ id: 'r-4', code: 'H4', name: '清空防火墙', deleted: true }),
    ])
    renderPage()

    const h1 = await screen.findByRole('article', { name: '审批规则 H1' })
    expect(within(h1).getByText('内置')).toBeInTheDocument()
    expect(within(h1).queryByText('已自定义')).toBeNull()
    expect(within(h1).getByText('command_run 的 command 匹配正则 shutdown 或 reboot')).toBeInTheDocument()

    const h2 = screen.getByRole('article', { name: '审批规则 H2' })
    expect(within(h2).getByText('已自定义')).toBeInTheDocument()
    expect(within(h2).getByText('任意工具 的 任意参数 匹配正则 (?i)drop table；或 http_request 的 method 是 DELETE')).toBeInTheDocument()

    const h3 = screen.getByRole('article', { name: '审批规则 H3' })
    expect(within(h3).queryByText('内置')).toBeNull()
    expect(within(h3).getByText('web_fetch 的每一次操作')).toBeInTheDocument()

    // 删除的内置规则不在正常列表里，单列在「已删除的内置规则」
    expect(screen.queryByRole('article', { name: '审批规则 H4' })).toBeNull()
    const deleted = screen.getByRole('region', { name: '已删除的内置规则' })
    await user.click(within(deleted).getByRole('button', { name: '恢复' }))
    await waitFor(() => expect(mRestore).toHaveBeenCalledWith('r-4'))
  })

  it('仅剩已删除的内置规则时仍能恢复，恢复后回到正常列表', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValueOnce([rule({ deleted: true })]).mockResolvedValue([rule()])
    renderPage()
    const deleted = await screen.findByRole('region', { name: '已删除的内置规则' })
    expect(screen.queryByRole('checkbox', { name: '全选' })).toBeNull()
    await user.click(within(deleted).getByRole('button', { name: '恢复' }))
    expect(await screen.findByRole('article', { name: '审批规则 H1' })).toBeVisible()
    expect(mRestore).toHaveBeenCalledWith('r-1')
    expect(deleted).not.toBeInTheDocument()
  })

  it('新建：工具下拉框列出工具目录、只写工具名，缺省 command_run 的 command；逐行写值；保存提交结构化的触发条件', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValue([])
    renderPage()

    await user.click(await screen.findByRole('button', { name: '新建' }))
    await user.type(screen.getByLabelText('名称'), '格式化磁盘')
    await user.type(screen.getByLabelText(/^说明/), '整块盘的数据会被抹掉')

    // 第一条：缺省就是 command_run 的 command，参数的说明在悬停提示里
    const t1 = await screen.findByRole('group', { name: '触发条件 1' })
    const tool1 = within(t1).getByLabelText('触发条件 1 的工具')
    await waitFor(() => expect(within(tool1).getAllByRole('option').map((o) => o.textContent)).toEqual(['任意工具', 'http_request', 'command_run']))
    expect(tool1).toHaveValue('command_run')
    expect(within(t1).getByLabelText('参数')).toHaveValue('command')
    expect(within(t1).getByLabelText('参数')).toHaveAttribute('title', '要执行的命令')
    await user.selectOptions(within(t1).getByLabelText('匹配方式'), 'regex')
    await user.type(within(t1).getByLabelText('值'), 'mkfs{Enter}wipefs')

    // 第二条：换成另一个工具，参数从它的参数里选
    await user.click(screen.getByRole('button', { name: '加触发条件' }))
    const t2 = screen.getByRole('group', { name: '触发条件 2' })
    await user.selectOptions(within(t2).getByLabelText('触发条件 2 的工具'), 'http_request')
    expect(within(t2).getByLabelText('参数')).toHaveValue('')
    await user.selectOptions(within(t2).getByLabelText('参数'), 'method')
    await user.selectOptions(within(t2).getByLabelText('匹配方式'), 'is')
    await user.type(within(t2).getByLabelText('值'), 'DELETE')

    await user.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() =>
      expect(mCreate).toHaveBeenCalledWith({
        name: '格式化磁盘',
        description: '整块盘的数据会被抹掉',
        triggers: [
          { tool: 'command_run', conditions: [{ field: 'command', match: 'regex', values: ['mkfs', 'wipefs'] }] },
          { tool: 'http_request', conditions: [{ field: 'method', match: 'is', values: ['DELETE'] }] },
        ],
        scenarios: null,
        enabled: true,
      }),
    )
  })

  it('选任意工具时参数退回任意参数且不能选；去掉全部参数条件时提示每次操作都会拦', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValue([])
    renderPage()
    await user.click(await screen.findByRole('button', { name: '新建' }))
    const t1 = await screen.findByRole('group', { name: '触发条件 1' })
    await waitFor(() => expect(within(t1).getByLabelText('参数')).toHaveValue('command'))
    await user.selectOptions(within(t1).getByLabelText('触发条件 1 的工具'), '')
    expect(within(t1).getByLabelText('参数')).toHaveValue('')
    expect(within(t1).getByLabelText('参数')).toBeDisabled()
    await user.click(within(t1).getByRole('button', { name: '删掉触发条件 1 的参数条件 1' }))
    expect(within(t1).getByText('任意工具 的每次操作都会被拦')).toBeInTheDocument()
  })

  it('旧规则里已不存在的工具留在下拉框里看得见，不能保存，换掉即可', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValue([rule({ triggers: [{ tool: 'gone_tool', conditions: [{ match: 'contains', values: ['x'] }] }] })])
    renderPage()
    const h1 = await screen.findByRole('article', { name: '审批规则 H1' })
    await user.click(within(h1).getByRole('button', { name: '编辑' }))
    const t1 = await screen.findByRole('group', { name: '触发条件 1' })
    await waitFor(() => expect(screen.getByText('触发条件 1：没有工具 gone_tool')).toBeInTheDocument())
    expect(within(t1).getByLabelText('触发条件 1 的工具')).toHaveValue('gone_tool')
    expect(screen.getByRole('button', { name: '保存' })).toBeDisabled()
    await user.selectOptions(within(t1).getByLabelText('触发条件 1 的工具'), 'command_run')
    expect(screen.getByRole('button', { name: '保存' })).toBeEnabled()
  })

  it('编辑：带着原来的触发条件与启用状态整体提交', async () => {
    const user = userEvent.setup()
    mList.mockResolvedValue([rule({ enabled: false })])
    renderPage()
    const h1 = await screen.findByRole('article', { name: '审批规则 H1' })
    await user.click(within(h1).getByRole('button', { name: '编辑' }))
    const name = await screen.findByLabelText('名称')
    await user.clear(name)
    await user.type(name, '关机')
    await user.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() =>
      expect(mUpdate).toHaveBeenCalledWith('r-1', {
        name: '关机',
        description: '关机、重启：机器上正在跑的一切都会中断。',
        triggers: [{ tool: 'command_run', conditions: [{ field: 'command', match: 'regex', values: ['shutdown', 'reboot'] }] }],
        scenarios: null,
        enabled: false,
      }),
    )
  })
})
