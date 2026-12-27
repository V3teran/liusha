import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider, type UseQueryResult } from '@tanstack/react-query'
import type { ApprovalRule, OperationSpec } from '@/api/governance'
import { createApprovalRule, getApprovalCatalog, updateApprovalRule } from '@/api/governance'
import { useToastStore } from '@/components/ui/toast'
import type { ScenarioListItem } from '@/api/types'
import { ApprovalRuleEditor } from './ApprovalRuleEditor'

// 只替换目录与保存接口；触发条件的编辑与归一走 TriggersEditor 真身（它自己的测试另算）
vi.mock('@/api/governance', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/api/governance')>()),
  getApprovalCatalog: vi.fn(),
  createApprovalRule: vi.fn(),
  updateApprovalRule: vi.fn(),
}))
vi.mock('@/features/scenarios/useScenarioQueries', () => ({
  useScenarioOptions: () =>
    ({ data: scenarios }) as unknown as UseQueryResult<ScenarioListItem[]>,
}))
const mCatalog = getApprovalCatalog as unknown as ReturnType<typeof vi.fn>
const mCreate = createApprovalRule as unknown as ReturnType<typeof vi.fn>
const mUpdate = updateApprovalRule as unknown as ReturnType<typeof vi.fn>

const catalog: OperationSpec[] = [
  { tool: 'command_run', fields: [{ name: 'command', description: '命令' }] },
  { tool: 'http_request', fields: [{ name: 'url', description: 'URL' }, { name: 'method', description: '方法' }] },
] as never

const scenarios = [
  { code: 'ctf', name: 'CTF 实战', enabled: true, customized: [], shadows_builtin: false },
  { code: 'old', name: '旧演练', enabled: false, customized: [], shadows_builtin: false },
] as never as ScenarioListItem[]

function rule(over: Partial<ApprovalRule> = {}): ApprovalRule {
  return {
    id: 'r1',
    code: 'H9',
    name: '删除类请求',
    description: '删除数据的命令要先问人',
    triggers: [{ tool: 'command_run', conditions: [{ field: 'command', match: 'contains', values: ['rm -rf'] }] }],
    scenarios: null,
    enabled: true,
    builtin: false,
    modified: false,
    deleted: false,
    created_at: '',
    updated_at: '',
    ...over,
  }
}

function renderEditor(r: ApprovalRule | null) {
  const props = { rule: r, onCancel: vi.fn(), onSaved: vi.fn(), onDirtyChange: vi.fn() }
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(
    <QueryClientProvider client={qc}>
      <ApprovalRuleEditor {...props} />
    </QueryClientProvider>,
  )
  return props
}

const nameBox = () => screen.getByLabelText('名称')
const bodyBox = () => screen.getByLabelText('说明')
const valueBox = () => screen.getByLabelText('值')
const saveButton = () => screen.getByRole('button', { name: '保存' })
const lastToast = () => useToastStore.getState().items.at(-1)

describe('审批规则的行内编辑器', () => {
  beforeEach(() => {
    mCatalog.mockReset().mockResolvedValue(catalog)
    mCreate.mockReset().mockResolvedValue(rule())
    mUpdate.mockReset().mockResolvedValue(rule())
  })

  it('新建：名称说明为空、一条缺省触发条件（command_run 的 command）、适用全部任务；必填没写全不能保存', () => {
    renderEditor(null)
    expect(screen.getByRole('form', { name: '新的审批规则' })).toBeInTheDocument()
    expect(nameBox()).toHaveValue('')
    expect(bodyBox()).toHaveValue('')
    expect((screen.getByLabelText('触发条件 1 的工具') as HTMLSelectElement).value).toBe('command_run')
    expect(within(screen.getByRole('group', { name: '触发条件 1' })).getByLabelText('参数')).toHaveValue('command')
    expect(screen.getByRole('switch', { name: '全部任务' })).toBeChecked()
    expect(saveButton()).toBeDisabled()
  })

  it('缺省触发条件还没有值：问题写在一旁，写上值并填齐必填后才能保存', async () => {
    const user = userEvent.setup()
    renderEditor(null)
    expect(screen.getByText('触发条件 1 的参数条件 1 缺少值')).toBeInTheDocument()
    expect(saveButton()).toBeDisabled()

    await user.type(nameBox(), '删除类请求')
    await user.type(bodyBox(), '删除数据的命令要先问人')
    await user.type(valueBox(), 'rm -rf')
    expect(screen.queryByText(/缺少值/)).toBeNull()
    expect(saveButton()).toBeEnabled()
  })

  it('保存提交的是定稿写法：名称说明去空白、触发条件归一、全部任务时场景为空；成功报已添加并收起', async () => {
    const user = userEvent.setup()
    const { onSaved } = renderEditor(null)
    await user.type(nameBox(), '  删除类请求 ')
    await user.type(bodyBox(), ' 删除数据的命令要先问人 ')
    await user.type(valueBox(), 'rm -rf')
    await user.click(saveButton())
    await waitFor(() =>
      expect(mCreate).toHaveBeenCalledWith({
        name: '删除类请求',
        description: '删除数据的命令要先问人',
        triggers: [{ tool: 'command_run', conditions: [{ field: 'command', match: 'contains', values: ['rm -rf'] }] }],
        scenarios: null,
        enabled: true,
      }),
    )
    expect(lastToast()?.message).toBe('审批规则已添加')
    expect(onSaved).toHaveBeenCalledTimes(1)
  })

  it('编辑已有规则：载入原值，只加空白不算改过，动了正文才报脏', async () => {
    const user = userEvent.setup()
    const { onDirtyChange } = renderEditor(rule({ builtin: true }))
    expect(screen.getByRole('form', { name: '编辑审批规则 H9' })).toBeInTheDocument()
    expect(nameBox()).toHaveValue('删除类请求')
    expect(valueBox()).toHaveValue('rm -rf')
    expect(onDirtyChange).toHaveBeenCalledWith(false)

    await user.type(nameBox(), '   ')
    expect(onDirtyChange).toHaveBeenLastCalledWith(false)
    await user.type(bodyBox(), '补一句')
    expect(onDirtyChange).toHaveBeenLastCalledWith(true)
  })

  it('编辑保存走更新并沿用启用状态，成功报编号', async () => {
    const user = userEvent.setup()
    const { onSaved } = renderEditor(rule({ enabled: false }))
    await user.clear(bodyBox())
    await user.type(bodyBox(), '改后的说明')
    await user.click(saveButton())
    await waitFor(() =>
      expect(mUpdate).toHaveBeenCalledWith(
        'r1',
        expect.objectContaining({ name: '删除类请求', description: '改后的说明', enabled: false }),
      ),
    )
    expect(mCreate).not.toHaveBeenCalled()
    expect(lastToast()?.message).toBe('H9 已保存')
    expect(onSaved).toHaveBeenCalledTimes(1)
  })

  it('限定场景：一个没选不能保存并提示至少选一个；勾上才能保存，提交带勾选的编号', async () => {
    const user = userEvent.setup()
    renderEditor(null)
    await user.type(nameBox(), '删除类请求')
    await user.type(bodyBox(), '删除数据的命令要先问人')
    await user.type(valueBox(), 'rm -rf')

    // 关掉「全部任务」：范围落到指定场景，还没选
    await user.click(screen.getByRole('switch', { name: '全部任务' }))
    expect(screen.getByText('至少选一个场景')).toBeInTheDocument()
    expect(saveButton()).toBeDisabled()

    await user.click(screen.getByRole('button', { name: /CTF 实战/ }))
    expect(saveButton()).toBeEnabled()
    await user.click(saveButton())
    await waitFor(() => expect(mCreate).toHaveBeenCalledWith(expect.objectContaining({ scenarios: ['ctf'] })))
  })

  it('停用的场景在芯片上标注，照常可以勾选', async () => {
    const user = userEvent.setup()
    renderEditor(null)
    await user.click(screen.getByRole('switch', { name: '全部任务' }))
    expect(screen.getByRole('button', { name: /旧演练（已停用）/ })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /旧演练/ }))
    await user.click(screen.getByRole('button', { name: /旧演练/ })) // 再点一次取消
    expect(screen.getByText('至少选一个场景')).toBeInTheDocument()
  })
})
