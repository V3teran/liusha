import { describe, expect, it } from 'vitest'
import { describeTrigger, describeTriggers, operationFields, operationLine } from './approvalText'
import type { RuleTrigger } from '@/api/governance'

const trigger = (tool: string, field: string, match: RuleTrigger['conditions'] extends (infer C)[] | undefined ? C['match'] : never, values: string[]): RuleTrigger => ({
  tool,
  conditions: [{ field, match, values }],
})

describe('approvalText 审批读法', () => {
  it('describeTrigger：无条件 = 每一次操作', () => {
    expect(describeTrigger({ tool: 'command_run', conditions: [] })).toBe('command_run 的每一次操作')
    expect(describeTrigger({ tool: '', conditions: [] })).toBe('任意工具 的每一次操作')
  })

  it('describeTrigger：条件读成一句，三种匹配各有措辞', () => {
    expect(describeTrigger(trigger('command_run', 'command', 'contains', ['rm -rf']))).toBe(
      'command_run 的 command 包含 rm -rf',
    )
    expect(describeTrigger(trigger('http_request', 'url', 'is', ['https://t']))).toBe(
      'http_request 的 url 是 https://t',
    )
    expect(describeTrigger(trigger('command_run', 'args', 'regex', ['a', 'b']))).toBe(
      'command_run 的 args 匹配正则 a 或 b',
    )
  })

  it('describeTriggers：多条以「；或」串联', () => {
    expect(
      describeTriggers([
        trigger('command_run', 'command', 'contains', ['x']),
        trigger('http_request', 'url', 'is', ['https://t']),
      ]),
    ).toBe('command_run 的 command 包含 x；或 http_request 的 url 是 https://t')
  })

  it('operationFields：过滤空值并按参数名排序', () => {
    expect(
      operationFields({ tool: 'command_run', fields: { b: '2', a: '1', empty: '' } }),
    ).toEqual([
      ['a', '1'],
      ['b', '2'],
    ])
  })

  it('operationLine：有参数带工具名与参数表；过长截断', () => {
    expect(operationLine({ tool: 'command_run', fields: { command: 'echo hi' } })).toBe(
      'command_run（command：echo hi）',
    )
    expect(operationLine({ tool: 'command_run', fields: {} })).toBe('command_run')
    const long = 'x'.repeat(100)
    expect(operationLine({ tool: 't', fields: { a: long } })).toBe(
      `t（a：${'x'.repeat(80)}…）`,
    )
  })
})
