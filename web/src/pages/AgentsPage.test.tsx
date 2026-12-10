import { describe, expect, it, vi, beforeEach } from 'vitest'
import { render, screen, waitFor, fireEvent, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { AgentsPage } from './AgentsPage'
import {
  deletePromptArchive,
  getAgent,
  listAgentsPaged,
  listSkillCandidates,
  listToolCandidates,
  patchAgent,
  resetAgent,
} from '@/api/config'
import type { Agent, AgentDetail, AgentListItem, Tool, ToolKind } from '@/api/types'
import { ConfirmHost } from '@/components/ui/confirm'
import { Toaster } from '@/components/ui/toast'

vi.mock('@/api/config', () => ({
  listAgentsPaged: vi.fn(),
  listToolCandidates: vi.fn(),
  listSkillCandidates: vi.fn(),
  getAgent: vi.fn(),
  patchAgent: vi.fn(),
  resetAgent: vi.fn(),
  deletePromptArchive: vi.fn(),
}))

const mList = listAgentsPaged as unknown as ReturnType<typeof vi.fn>
const mGet = getAgent as unknown as ReturnType<typeof vi.fn>
const mPatch = patchAgent as unknown as ReturnType<typeof vi.fn>
const mReset = resetAgent as unknown as ReturnType<typeof vi.fn>
const mDeleteArchive = deletePromptArchive as unknown as ReturnType<typeof vi.fn>
const mListCandidates = listToolCandidates as unknown as ReturnType<typeof vi.fn>
const mListSkills = listSkillCandidates as unknown as ReturnType<typeof vi.fn>

function tool(name: string, kind: ToolKind, category: string, categoryName = category): Tool {
  return { name, kind, category, category_name: categoryName, description: `${name} 描述`, sort_order: 0, availability: 'available' }
}

const FUNCTION_TOOLS = [tool('credential_read', 'function', 'credentials'), tool('credential_write', 'function', 'credentials')]
const CLI_TOOLS = [tool('nmap', 'cli', 'scan'), tool('nuclei', 'cli', 'vulnscan')]

function agent(o: Partial<Agent> = {}): Agent {
  return {
    code: 'executor',
    name: '执行者',
    charter: '出厂章程',
    description: '按动作取证',
    function_tools: ['credential_read'],
    cli_tools: [],
    skills: [],
    max_iterations: 20,
    complexity: 'medium',
    ...o,
  }
}

// 详情：未给 defaults 时出厂值即生效值（无自定义）。
function detail(o: Partial<Agent> = {}, extra: Partial<AgentDetail> = {}): AgentDetail {
  const a = agent(o)
  const { code: _c, name: _n, ...editable } = a
  return { agent: a, defaults: editable, overrides: {}, prompt_archive: null, contract: '输出契约原文', ...extra }
}

const listItem = (a: Agent, o: Partial<AgentListItem> = {}): AgentListItem => ({
  ...a,
  customized: [],
  has_prompt_archive: false,
  ...o,
})

const renderPage = () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <AgentsPage />
        <ConfirmHost />
        <Toaster />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

function setup(d: AgentDetail, item: Partial<AgentListItem> = {}) {
  mList.mockResolvedValue({ agents: [listItem(d.agent, item)], total: 1 })
  mGet.mockResolvedValue(d)
  renderPage()
}

async function openEditor() {
  await userEvent.click(await screen.findByRole('button', { name: /执行者/ }))
  await screen.findByRole('dialog')
  await screen.findByLabelText('调度摘要', { exact: false })
}

const saveBtn = () => screen.getByText('保存').closest('button') as HTMLButtonElement

describe('AgentsPage', () => {
  beforeEach(() => {
    for (const m of [mList, mGet, mPatch, mReset, mDeleteArchive, mListCandidates, mListSkills]) m.mockReset()
    mListCandidates.mockImplementation((kind: ToolKind) => Promise.resolve(kind === 'function' ? FUNCTION_TOOLS : CLI_TOOLS))
    mListSkills.mockResolvedValue([])
    mPatch.mockResolvedValue(detail())
  })

  it('列表卡片展示中文名、英文标识与自定义标记', async () => {
    setup(detail(), { customized: ['charter', 'skills'], has_prompt_archive: true })
    const card = await screen.findByRole('button', { name: /执行者/ })
    expect(card.textContent).toContain('executor')
    expect(card.textContent).toContain('已自定义 2 项')
    expect(card.textContent).toContain('待处理的旧提示词')
  })

  it('编辑调度摘要后保存：只提交改动字段，按 code 寻址', async () => {
    setup(detail())
    await openEditor()
    const summary = screen.getByLabelText('调度摘要', { exact: false }) as HTMLInputElement
    expect(saveBtn().disabled).toBe(true)
    await userEvent.clear(summary)
    await userEvent.type(summary, '新分工摘要')
    await userEvent.click(saveBtn())
    await waitFor(() => expect(mPatch).toHaveBeenCalled())
    expect(mPatch.mock.calls[0]).toEqual(['executor', { description: '新分工摘要' }])
  })

  it('挑选模式勾选工具：提交 {on, off} 操作', async () => {
    setup(detail())
    await openEditor()
    await userEvent.click(screen.getByRole('tab', { name: '内部工具' }))
    const selected = (await screen.findByText('credential_read')).closest('button') as HTMLButtonElement
    expect(selected.getAttribute('aria-pressed')).toBe('true')
    await userEvent.click(screen.getByText('credential_write'))
    await userEvent.click(saveBtn())
    await waitFor(() => expect(mPatch).toHaveBeenCalled())
    expect(mPatch.mock.calls[0][1]).toEqual({ function_tools: { on: ['credential_write'], off: [] } })
  })

  it('出厂为「全部」：全部勾选且开关打开、无改动', async () => {
    setup(detail({ cli_tools: ['*'] }))
    await openEditor()
    await userEvent.click(screen.getByRole('tab', { name: '外部工具' }))
    for (const name of ['nmap', 'nuclei']) {
      expect(((await screen.findByText(name)).closest('button') as HTMLButtonElement).getAttribute('aria-pressed')).toBe('true')
    }
    expect((screen.getByLabelText('全部（含以后新增）') as HTMLInputElement).checked).toBe(true)
    expect(saveBtn().disabled).toBe(true)
  })

  it('「全部」中取消一项：只提交 off 该项（以后新增的工具仍自动装配）', async () => {
    setup(detail({ cli_tools: ['*'] }))
    await openEditor()
    await userEvent.click(screen.getByRole('tab', { name: '外部工具' }))
    await userEvent.click(await screen.findByText('nuclei'))
    await userEvent.click(saveBtn())
    await waitFor(() => expect(mPatch).toHaveBeenCalled())
    expect(mPatch.mock.calls[0][1]).toEqual({ cli_tools: { on: [], off: ['nuclei'] } })
  })

  it('关闭「全部」：取消 "*" 并显式勾选界面上仍勾着的项', async () => {
    setup(detail({ cli_tools: ['*'] }))
    await openEditor()
    await userEvent.click(screen.getByRole('tab', { name: '外部工具' }))
    await userEvent.click(await screen.findByLabelText('全部（含以后新增）'))
    await userEvent.click(screen.getByText('nuclei'))
    await userEvent.click(saveBtn())
    await waitFor(() => expect(mPatch).toHaveBeenCalled())
    expect(mPatch.mock.calls[0][1]).toEqual({ cli_tools: { on: ['nmap'], off: ['*'] } })
  })

  it('打开「全部」：勾选 "*" 与全部项', async () => {
    setup(detail())
    await openEditor()
    await userEvent.click(screen.getByRole('tab', { name: '外部工具' }))
    await userEvent.click(await screen.findByLabelText('全部（含以后新增）'))
    await userEvent.click(saveBtn())
    await waitFor(() => expect(mPatch).toHaveBeenCalled())
    expect(mPatch.mock.calls[0][1]).toEqual({ cli_tools: { on: ['*', 'nmap', 'nuclei'], off: [] } })
  })

  it('已自定义字段显示状态条；恢复默认后保留其它字段未保存的编辑', async () => {
    const customized = detail(
      { complexity: 'simple' },
      {
        defaults: { ...detail().defaults, complexity: 'medium' },
        overrides: {
          complexity: { kind: 'replace', default: 'medium', baseline: 'medium', default_changed: false, matches_default: false },
        },
      },
    )
    setup(customized)
    mReset.mockResolvedValue(detail({ complexity: 'medium' }))
    await openEditor()
    expect(screen.getByText('已自定义')).toBeTruthy()

    const summary = screen.getByLabelText('调度摘要', { exact: false }) as HTMLInputElement
    await userEvent.clear(summary)
    await userEvent.type(summary, '未保存的摘要')
    await userEvent.click(screen.getByText('恢复默认'))
    await userEvent.click(await screen.findByRole('button', { name: '恢复出厂' }))
    await waitFor(() => expect(mReset).toHaveBeenCalledWith('executor', 'complexity'))
    await waitFor(() => expect(screen.queryByText('已自定义')).toBeNull())
    expect((screen.getByLabelText('调度摘要', { exact: false }) as HTMLInputElement).value).toBe('未保存的摘要')
  })

  // 恢复请求在途时继续编辑：响应只替换被恢复的字段，期间的新编辑保留。
  it('恢复默认在途时的新编辑不被响应覆盖', async () => {
    const customized = detail(
      { complexity: 'simple' },
      {
        defaults: { ...detail().defaults, complexity: 'medium' },
        overrides: {
          complexity: { kind: 'replace', default: 'medium', baseline: 'medium', default_changed: false, matches_default: false },
        },
      },
    )
    setup(customized)
    let resolve!: (d: AgentDetail) => void
    mReset.mockImplementation(() => new Promise((r) => (resolve = r)))
    await openEditor()
    await userEvent.click(screen.getByText('恢复默认'))
    await userEvent.click(await screen.findByRole('button', { name: '恢复出厂' }))
    const summary = screen.getByLabelText('调度摘要', { exact: false }) as HTMLInputElement
    await userEvent.clear(summary)
    await userEvent.type(summary, '在途时的编辑')
    resolve(detail({ complexity: 'medium' }))
    await waitFor(() => expect(screen.queryByText('已自定义')).toBeNull())
    expect((screen.getByLabelText('调度摘要', { exact: false }) as HTMLInputElement).value).toBe('在途时的编辑')
  })

  it('出厂已更新：提示并可对比出厂', async () => {
    setup(
      detail(
        { charter: '我的章程' },
        {
          overrides: {
            charter: { kind: 'replace', default: '新出厂章程', baseline: '旧出厂章程', default_changed: true, matches_default: false },
          },
        },
      ),
    )
    await openEditor()
    await userEvent.click(screen.getByRole('tab', { name: '章程' }))
    expect(screen.getByText('出厂已更新')).toBeTruthy()
    await userEvent.click(screen.getByText('对比出厂'))
    expect(screen.getByText('+ 新出厂章程')).toBeTruthy()
    expect(screen.getAllByText('− 旧出厂章程').length).toBeGreaterThan(0)
  })

  it('章程页：只读展示输出契约；提示词归档可查看并删除', async () => {
    setup(detail({}, { prompt_archive: { prompt: '升级前我写的提示词', archived_at: '2026-11-09T00:00:00Z' } }))
    mDeleteArchive.mockResolvedValue(undefined)
    await openEditor()
    await userEvent.click(screen.getByRole('tab', { name: '章程' }))
    expect(screen.getByText('输出契约原文')).toBeTruthy()
    const archive = screen.getByRole('region', { name: '升级前的自定义提示词' })
    expect(within(archive).getByText('升级前我写的提示词')).toBeTruthy()
    await userEvent.click(within(archive).getByText('我已处理，删除归档'))
    await userEvent.click(await screen.findByRole('button', { name: '确认删除' }))
    await waitFor(() => expect(mDeleteArchive).toHaveBeenCalledWith('executor'))
    await waitFor(() => expect(screen.queryByRole('region', { name: '升级前的自定义提示词' })).toBeNull())
  })

  it('有未保存更改时关闭需确认：拒绝则留、确认则弃', async () => {
    setup(detail())
    await openEditor()
    await userEvent.type(screen.getByLabelText('调度摘要', { exact: false }), 'x')
    await userEvent.click(screen.getByRole('button', { name: '关闭' }))
    await userEvent.click(await screen.findByRole('button', { name: '取消' }))
    await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
    expect(screen.getByRole('dialog')).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: '关闭' }))
    await userEvent.click(await screen.findByRole('button', { name: '丢弃修改' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  it('每轮最多步数逐键钳到 ≥0 整数（0 = 不限，没有上界）', async () => {
    setup(detail())
    await openEditor()
    const input = screen.getByLabelText('每轮最多步数', { exact: false }) as HTMLInputElement
    fireEvent.change(input, { target: { value: '-5' } })
    expect(input.value).toBe('0')
    fireEvent.change(input, { target: { value: '3.7' } })
    expect(input.value).toBe('3')
    fireEvent.change(input, { target: { value: '5000' } })
    expect(input.value).toBe('5000')
  })

  it('工具候选拉取失败时降级为空、不拖垮页面', async () => {
    mListCandidates.mockRejectedValue(new Error('500'))
    setup(detail())
    await openEditor()
    expect(screen.queryByText('nmap')).toBeNull()
  })
})
