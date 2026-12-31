import { describe, expect, it, vi, beforeEach } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { PoolView } from './PoolView'
import { listProviders, listPools, savePool, clearPool } from '@/api/models'
import type { ModelPool, PoolMemberConfig, ProviderConfig } from '@/api/types'

vi.mock('@/api/models', () => ({
  listProviders: vi.fn(),
  listPools: vi.fn(),
  savePool: vi.fn(),
  clearPool: vi.fn(),
}))

const mSave = savePool as unknown as ReturnType<typeof vi.fn>

const providers = ['a', 'b', 'c'].map(
  (code) => ({ code, display_name: code.toUpperCase(), enabled: true, key_present: true, supports_tools: true }) as ProviderConfig,
)

// 池的当前状态：listPools 读它，savePool / clearPool 改它——保存成功后失效重拉，页面落到保存后的样子。
let pools: ModelPool[]

beforeEach(() => {
  pools = []
  vi.mocked(listProviders).mockResolvedValue(providers)
  vi.mocked(listPools).mockImplementation(async () => ({ pools }))
  mSave.mockReset()
  mSave.mockImplementation(async (role: string, members: PoolMemberConfig[]) => {
    const pool = { role, members }
    pools = [...pools.filter((p) => p.role !== role), pool]
    return pool
  })
  vi.mocked(clearPool).mockImplementation(async (role: string) => {
    pools = pools.filter((p) => p.role !== role)
  })
})

function renderView() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={queryClient}>
      <PoolView />
    </QueryClientProvider>,
  )
}

// 一行里有几个顺位组、各组的标签是什么。
function tierLabels(role: string) {
  const row = screen.getByTestId(`pool-row-${role}`)
  return within(row)
    .getAllByText(/^顺位 \d+$/)
    .map((el) => el.textContent)
}

describe('PoolView（模型池分区）', () => {
  it('移除顺位 1 的成员：顺位 2 的补到顺位 1，不留空的顺位', async () => {
    pools = [{ role: 'planner', members: [{ provider_code: 'a', tier: 1 }, { provider_code: 'b', tier: 2 }] }]
    renderView()
    const row = await screen.findByTestId('pool-row-planner')
    expect(tierLabels('planner')).toEqual(['顺位 1', '顺位 2'])

    await userEvent.click(within(row).getByRole('button', { name: '移除 A' }))
    await waitFor(() => expect(mSave).toHaveBeenCalledWith('planner', [{ provider_code: 'b', tier: 1 }]))
    await waitFor(() => expect(tierLabels('planner')).toEqual(['顺位 1']))
    expect(within(row).getByText('B')).toBeTruthy()
  })

  it('提前一档：这一组与上一组互换顺位', async () => {
    pools = [{ role: 'planner', members: [{ provider_code: 'a', tier: 1 }, { provider_code: 'b', tier: 2 }] }]
    renderView()
    const row = await screen.findByTestId('pool-row-planner')

    await userEvent.click(within(row).getByRole('button', { name: '把 B 所在组提前一档' }))
    await waitFor(() =>
      expect(mSave).toHaveBeenCalledWith('planner', [
        { provider_code: 'b', tier: 1 },
        { provider_code: 'a', tier: 2 },
      ]),
    )
    await waitFor(() => expect(within(row).getByText('顺位 2')).toBeTruthy())
    expect(tierLabels('planner')).toEqual(['顺位 1', '顺位 2'])
  })

  it('数据里留着空档时按先后显示：没有空的顺位', async () => {
    pools = [{ role: 'planner', members: [{ provider_code: 'b', tier: 2 }, { provider_code: 'c', tier: 4 }] }]
    renderView()
    await screen.findByTestId('pool-row-planner')
    expect(tierLabels('planner')).toEqual(['顺位 1', '顺位 2'])
  })

  it('加成员落在最后一档', async () => {
    pools = [{ role: 'planner', members: [{ provider_code: 'a', tier: 1 }] }]
    renderView()
    await screen.findByTestId('pool-row-planner')

    await userEvent.selectOptions(screen.getByLabelText('给「规划者」加一名成员'), 'b')
    await waitFor(() =>
      expect(mSave).toHaveBeenCalledWith('planner', [
        { provider_code: 'a', tier: 1 },
        { provider_code: 'b', tier: 2 },
      ]),
    )
  })
})
