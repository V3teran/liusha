import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { CorpusScopeSelect } from './CorpusScopeSelect'
import { useScenarioOptions } from '@/features/scenarios/useScenarioQueries'

// 场景清单来自 useScenarioOptions：打桩成可注入的假取值。
vi.mock('@/features/scenarios/useScenarioQueries', () => ({
  useScenarioOptions: vi.fn(() => ({ data: [], isPending: false })),
}))

const mockOptions = useScenarioOptions as unknown as ReturnType<typeof vi.fn>

const SCENARIOS = [
  { code: 'ctf', name: 'CTF', enabled: true },
  { code: 'pentest', name: '渗透测试', enabled: true },
  { code: 'off', name: '停用的场景', enabled: false },
]

describe('CorpusScopeSelect 适用范围选择框', () => {
  it('空值选「通用」，现存场景逐项列出', async () => {
    mockOptions.mockReturnValue({ data: SCENARIOS.filter((s) => s.enabled !== false), isPending: false })
    render(<CorpusScopeSelect value={null} onChange={vi.fn()} aria-label="适用范围" />)
    const select = screen.getByRole('combobox', { name: '适用范围' }) as HTMLSelectElement
    expect(select.value).toBe('')
    expect(screen.getByRole('option', { name: '通用' })).toBeTruthy()
    await waitFor(() => expect(screen.getByRole('option', { name: 'CTF' })).toBeTruthy())
    expect(screen.getByRole('option', { name: '渗透测试' })).toBeTruthy()
  })

  it('空值文案可换：检索视角叫「无场景」', () => {
    mockOptions.mockReturnValue({ data: [], isPending: false })
    render(<CorpusScopeSelect value={null} onChange={vi.fn()} emptyLabel="无场景" />)
    expect(screen.getByRole('option', { name: '无场景' })).toBeTruthy()
    expect(screen.queryByRole('option', { name: '通用' })).toBeNull()
  })

  it('停用的场景也列出，标注「（已停用）」', async () => {
    mockOptions.mockReturnValue({ data: SCENARIOS, isPending: false })
    render(<CorpusScopeSelect value={null} onChange={vi.fn()} />)
    await waitFor(() => expect(screen.getByRole('option', { name: '停用的场景（已停用）' })).toBeTruthy())
  })

  it('当前值指向的场景已不存在：保留值并标注「（场景已删除）」，不悄悄换掉', () => {
    mockOptions.mockReturnValue({ data: SCENARIOS, isPending: false })
    render(<CorpusScopeSelect value="gone" onChange={vi.fn()} />)
    const select = screen.getByRole('combobox') as HTMLSelectElement
    expect(select.value).toBe('gone')
    expect(screen.getByRole('option', { name: 'gone（场景已删除）' })).toBeTruthy()
  })

  it('场景清单还没取到时，删除标注显示「加载中…」', () => {
    mockOptions.mockReturnValue({ data: undefined, isPending: true })
    render(<CorpusScopeSelect value="gone" onChange={vi.fn()} />)
    expect(screen.getByRole('option', { name: '加载中…' })).toBeTruthy()
  })

  it('选空回传 null，选场景回传 code', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    mockOptions.mockReturnValue({ data: SCENARIOS, isPending: false })
    render(<CorpusScopeSelect value="ctf" onChange={onChange} />)
    await waitFor(() => expect(screen.getByRole('option', { name: 'CTF' })).toBeTruthy())
    await user.selectOptions(screen.getByRole('combobox'), '')
    expect(onChange).toHaveBeenLastCalledWith(null)
    await user.selectOptions(screen.getByRole('combobox'), 'pentest')
    expect(onChange).toHaveBeenLastCalledWith('pentest')
  })
})
