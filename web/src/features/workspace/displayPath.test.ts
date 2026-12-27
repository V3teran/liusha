import { describe, expect, it } from 'vitest'
import { displayPath } from './displayPath'

describe('displayPath 工作区展示名', () => {
  it('剥掉前导的批次与任务 UUID 段', () => {
    expect(
      displayPath('0f0e0d0c-0b0a-4948-8476-b3a2c1d0e9f8/123e4567-e89b-4123-a456-426614174000/out/report.md'),
    ).toBe('out/report.md')
  })

  it('只剥前导的 UUID 段；中段的 UUID 保留', () => {
    expect(displayPath('123e4567-e89b-4123-a456-426614174000/x.md')).toBe('x.md')
    expect(
      displayPath('data/123e4567-e89b-4123-a456-426614174000/x.md'),
    ).toBe('data/123e4567-e89b-4123-a456-426614174000/x.md')
  })

  it('无 UUID 前缀的原样返回', () => {
    expect(displayPath('console/app.log')).toBe('console/app.log')
    expect(displayPath('x.md')).toBe('x.md')
  })
})
