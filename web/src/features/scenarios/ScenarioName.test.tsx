import { render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { ScenarioName } from './ScenarioName'
import { useScenarioOptions } from './useScenarioQueries'

// 场景清单打桩成可注入的假取值。
vi.mock('./useScenarioQueries', () => ({
  useScenarioOptions: vi.fn(() => ({ data: [] })),
}))

const mockOptions = useScenarioOptions as unknown as ReturnType<typeof vi.fn>

describe('ScenarioName 场景名', () => {
  it('空 code 显示「无场景」', () => {
    render(<ScenarioName code="" />)
    expect(screen.getByText('无场景')).toBeTruthy()
  })

  it('按 code 显示当前名称', async () => {
    mockOptions.mockReturnValue({ data: [{ code: 'ctf', name: 'CTF' }] })
    render(<ScenarioName code="ctf" />)
    await waitFor(() => expect(screen.getByText('CTF')).toBeTruthy())
  })

  it('清单里没有的 code 原样显示 code，不编一个名字', () => {
    mockOptions.mockReturnValue({ data: [] })
    render(<ScenarioName code="ctf" />)
    expect(screen.getByText('ctf')).toBeTruthy()
  })
})
