import { describe, expect, it } from 'vitest'
import { NO_SCENARIO, selectableScenarios } from './ScenarioSelect'
import type { ScenarioListItem } from '@/api/types'

function scenario(code: string, opts?: { enabled?: boolean; isDefault?: boolean }): ScenarioListItem {
  return {
    code,
    name: code,
    description: '',
    enabled: opts?.enabled ?? true,
    is_default: opts?.isDefault ?? false,
    customized: [],
    shadows_builtin: false,
    body: '正文',
    is_builtin: false,
  }
}

describe('selectableScenarios 可选场景', () => {
  it('只列启用的场景；缺省场景排第一', () => {
    const all = [
      scenario('ctf'),
      scenario('dvwa', { isDefault: true }),
      scenario('disabled', { enabled: false }),
    ]
    const got = selectableScenarios(all)
    expect(got.map((s) => s.code)).toEqual(['dvwa', 'ctf'])
    expect(got.some((s) => s.code === 'disabled')).toBe(false)
  })

  it('全部停用时为空（选择框落「无场景」）', () => {
    expect(selectableScenarios([scenario('x', { enabled: false })])).toEqual([])
  })

  it('无场景的选项值是空串（与请求字段 scenario 一一对应）', () => {
    expect(NO_SCENARIO).toBe('')
  })
})
