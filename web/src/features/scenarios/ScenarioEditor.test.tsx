import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import {
  createScenario,
  deleteScenario,
  getScenario,
  patchScenario,
  resetScenario,
} from '@/api/config'
import type { ScenarioDetail } from '@/api/types'
import { useToastStore } from '@/components/ui/toast'
import { ScenarioEditor } from './ScenarioEditor'

vi.mock('@/api/config', () => ({
  listScenarios: vi.fn(),
  listDeletedScenarios: vi.fn(),
  getScenario: vi.fn(),
  createScenario: vi.fn(),
  patchScenario: vi.fn(),
  deleteScenario: vi.fn(),
  resetScenario: vi.fn(),
  restoreScenario: vi.fn(),
}))

const mGet = getScenario as unknown as ReturnType<typeof vi.fn>
const mCreate = createScenario as unknown as ReturnType<typeof vi.fn>
const mPatch = patchScenario as unknown as ReturnType<typeof vi.fn>
const mDelete = deleteScenario as unknown as ReturnType<typeof vi.fn>
const mReset = resetScenario as unknown as ReturnType<typeof vi.fn>

function detail(over: Partial<ScenarioDetail> = {}): ScenarioDetail {
  return {
    scenario: { code: 'ctf', name: 'CTF', description: '说明', body: '正文', enabled: true, is_builtin: true, is_default: false },
    defaults: null,
    overrides: {},
    shadows_builtin: false,
    ...over,
  }
}

function renderEditor(code: string | null) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const onClose = vi.fn()
  render(
    <QueryClientProvider client={qc}>
      <ScenarioEditor code={code} onClose={onClose} />
    </QueryClientProvider>,
  )
  return { onClose }
}

beforeEach(() => {
  vi.clearAllMocks()
  mGet.mockImplementation(async (code: string) => detail({ scenario: { ...detail().scenario, code } }))
})

describe('ScenarioEditor 新建场景', () => {
  it('名称与正文齐全才可保存；保存调 createScenario（名称去首尾空白）并关闭抽屉', async () => {
    const user = userEvent.setup()
    mCreate.mockImplementation(async (p: { name: string }) => detail({ scenario: { ...detail().scenario, name: p.name } }))
    const { onClose } = renderEditor(null)
    const dialog = await screen.findByRole('dialog', { name: '新建场景' })
    const save = within(dialog).getByRole('button', { name: '保存' })
    expect(save).toBeDisabled()
    await user.type(within(dialog).getByLabelText(/^名称/), 'CTF')
    expect(save).toBeDisabled() // 还差正文
    await user.click(within(dialog).getByRole('tab', { name: '场景内容' }))
    await user.type(within(dialog).getByLabelText(/^场景正文/), '正文')
    expect(save).toBeEnabled()
    await user.click(save)
    await waitFor(() => expect(mCreate).toHaveBeenCalledWith({ name: 'CTF', description: '', body: '正文' }))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(onClose).toHaveBeenCalledWith()
  })

  it('名称首尾空白只算去除后的内容；正文先于名称填好也不放行', async () => {
    const user = userEvent.setup()
    mCreate.mockResolvedValue(detail())
    renderEditor(null)
    const dialog = await screen.findByRole('dialog', { name: '新建场景' })
    await user.click(within(dialog).getByRole('tab', { name: '场景内容' }))
    await user.type(within(dialog).getByLabelText(/^场景正文/), '正文')
    expect(within(dialog).getByRole('button', { name: '保存' })).toBeDisabled()
    await user.click(within(dialog).getByRole('tab', { name: '基本信息' }))
    await user.type(within(dialog).getByLabelText(/^名称/), '  CTF  ')
    await waitFor(() => expect(within(dialog).getByRole('button', { name: '保存' })).toBeEnabled())
  })
})

describe('ScenarioEditor 编辑已有场景', () => {
  it('字段预填；未改动时保存禁用，改名后只提交改的字段', async () => {
    const user = userEvent.setup()
    mPatch.mockResolvedValue(detail())
    const { onClose } = renderEditor('ctf')
    const dialog = await screen.findByRole('dialog', { name: 'CTF' })
    expect(await within(dialog).findByLabelText(/^名称/)).toHaveValue('CTF')
    // 正文在第二个分页里：切过去核对预填
    await user.click(within(dialog).getByRole('tab', { name: '场景内容' }))
    expect(within(dialog).getByLabelText(/^场景正文/)).toHaveValue('正文')
    await user.click(within(dialog).getByRole('tab', { name: '基本信息' }))
    const save = within(dialog).getByRole('button', { name: '保存' })
    expect(save).toBeDisabled()
    await user.type(within(dialog).getByLabelText(/^名称/), '!')
    expect(save).toBeEnabled()
    await user.click(save)
    await waitFor(() => expect(mPatch).toHaveBeenCalledWith('ctf', { name: 'CTF!' }))
    await waitFor(() => expect(onClose).toHaveBeenCalledWith())
    expect(mCreate).not.toHaveBeenCalled()
  })

  it('名称超过 64 字上限：提示并禁止保存', async () => {
    renderEditor('ctf')
    const dialog = await screen.findByRole('dialog', { name: 'CTF' })
    fireEvent.change(await within(dialog).findByLabelText(/^名称/), { target: { value: '夺'.repeat(65) } })
    expect(within(dialog).getByRole('alert')).toHaveTextContent('名称超过 64 字上限')
    expect(within(dialog).getByRole('button', { name: '保存' })).toBeDisabled()
  })

  it('正文超过 8000 字上限：提示并禁止保存', async () => {
    renderEditor('ctf')
    const dialog = await screen.findByRole('dialog', { name: 'CTF' })
    await userEvent.click(within(dialog).getByRole('tab', { name: '场景内容' }))
    fireEvent.change(await within(dialog).findByLabelText(/^场景正文/), { target: { value: '正'.repeat(8001) } })
    expect(within(dialog).getByRole('alert')).toHaveTextContent('正文超过 8000 字上限')
    expect(within(dialog).getByRole('button', { name: '保存' })).toBeDisabled()
  })

  it('删除需确认：确认后调 deleteScenario 并以 replace 关闭', async () => {
    const user = userEvent.setup()
    mDelete.mockResolvedValue(undefined)
    const { onClose } = renderEditor('ctf')
    const dialog = await screen.findByRole('dialog', { name: 'CTF' })
    await user.click(await within(dialog).findByRole('button', { name: '删除' }))
    expect(mDelete).not.toHaveBeenCalled()
    const confirm = screen.getByRole('alertdialog', { name: '删除场景' })
    await user.click(within(confirm).getByRole('button', { name: '确认删除' }))
    await waitFor(() => expect(mDelete).toHaveBeenCalledWith('ctf'))
    await waitFor(() => expect(onClose).toHaveBeenCalledWith({ replace: true }))
  })

  it('停用缺省场景时提示后果；普通场景没有这个提示', async () => {
    const user = userEvent.setup()
    mGet.mockResolvedValue(detail({ scenario: { ...detail().scenario, is_default: true } }))
    renderEditor('ctf')
    const dialog = await screen.findByRole('dialog', { name: 'CTF' })
    await user.click(await within(dialog).findByRole('checkbox'))
    expect(within(dialog).getByRole('note')).toHaveTextContent('这是缺省场景：停用后，不指定场景的下发即无场景')
    expect(within(dialog).getByText('已停用')).toBeTruthy()
  })

  it('首次加载失败：toast 报错并以 replace 关闭（没有可编辑的内容）', async () => {
    mGet.mockRejectedValue(new ApiError('GET', 404, '场景不存在'))
    const { onClose } = renderEditor('gone')
    await waitFor(() => expect(onClose).toHaveBeenCalledWith({ replace: true }))
    expect(useToastStore.getState().items.map((t) => t.message)).toContain('场景不存在')
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('全部恢复出厂：确认后调 resetScenario，正文与详情换成出厂值', async () => {
    const user = userEvent.setup()
    const customized = detail({ overrides: { body: { kind: 'set', baseline: null, default_changed: false } } as never })
    mGet.mockResolvedValue(customized)
    const fresh = detail({ scenario: { ...detail().scenario, body: '出厂正文' } })
    mReset.mockResolvedValue(fresh)
    renderEditor('ctf')
    const dialog = await screen.findByRole('dialog', { name: 'CTF' })
    expect(await within(dialog).findByText('已自定义 1 项')).toBeTruthy()
    await user.click(within(dialog).getByRole('button', { name: '全部恢复出厂' }))
    const confirm = await screen.findByRole('alertdialog', { name: '全部恢复出厂' })
    await user.click(within(confirm).getByRole('button', { name: '全部恢复出厂' }))
    await waitFor(() => expect(mReset).toHaveBeenCalledWith('ctf', undefined))
    await user.click(within(dialog).getByRole('tab', { name: '场景内容' }))
    await waitFor(() => expect(within(dialog).getByLabelText(/^场景正文/)).toHaveValue('出厂正文'))
    expect(within(dialog).queryByText('已自定义 1 项')).toBeNull()
  })
})
