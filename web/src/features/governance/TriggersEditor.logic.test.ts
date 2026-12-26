import { describe, expect, it } from 'vitest'
import type { OperationSpec, RuleTrigger } from '@/api/governance'
import {
  conditionValues,
  fromDrafts,
  MAX_VALUE_RUNES,
  newTrigger,
  toDrafts,
  triggersProblem,
} from './TriggersEditor'

// 工具目录：command_run 只有 command 一个参数（新条件直接选它），http_request 有两个。
const catalog: OperationSpec[] = [
  { tool: 'command_run', fields: [{ name: 'command', label: '命令' }] },
  { tool: 'http_request', fields: [{ name: 'url', label: 'URL' }, { name: 'method', label: '方法' }] },
] as never

describe('conditionValues 条件的值', () => {
  it('每行一个，空行不算，去重', () => {
    expect(conditionValues({ match: 'contains', text: 'a\n\nb\na' })).toEqual(['a', 'b'])
  })

  it('contains 去首尾空白，regex 保留（空白是正则的一部分）', () => {
    expect(conditionValues({ match: 'contains', text: '  x  \n' })).toEqual(['x'])
    expect(conditionValues({ match: 'regex', text: '  x  ' })).toEqual(['  x  '])
  })
})

describe('toDrafts / fromDrafts 双向往返', () => {
  it('线上形态 → 草稿 → 线上形态，条件原样往返', () => {
    const original: RuleTrigger[] = [
      { tool: 'command_run', conditions: [{ field: 'command', match: 'contains', values: ['rm -rf', 'mkfs'] }] },
      { conditions: [{ match: 'is', values: ['https://t'] }] }, // 任意工具、任意参数
    ]
    const drafts = toDrafts(original)
    expect(drafts[0].tool).toBe('command_run')
    expect(drafts[0].conditions[0].text).toBe('rm -rf\nmkfs')
    expect(drafts[1].tool).toBe('')
    expect(fromDrafts(drafts)).toEqual(original)
  })

  it('草稿里空条件（无条件）往返成「每一次操作」', () => {
    const drafts = toDrafts([{ tool: 'command_run', conditions: [] }])
    expect(fromDrafts(drafts)).toEqual([{ tool: 'command_run' }])
  })
})

describe('newTrigger 新触发条件', () => {
  it('缺省落在 command_run 的 command 上（要先问人的几乎都是命令）', () => {
    const t = newTrigger()
    expect(t.tool).toBe('command_run')
    expect(t.conditions).toHaveLength(1)
    expect(t.conditions[0].field).toBe('command')
  })

  it('连续新建的 key 不重复', () => {
    const keys = [newTrigger().key, newTrigger().key]
    expect(keys[0]).not.toBe(keys[1])
  })
})

describe('triggersProblem 可提交性判定', () => {
  const ok = toDrafts([
    { tool: 'command_run', conditions: [{ field: 'command', match: 'contains', values: ['rm -rf'] }] },
  ])

  it('无触发条件不可提交', () => {
    expect(triggersProblem([], catalog)).toContain('至少一条触发条件')
  })

  it('目录里没有的工具不可提交', () => {
    const drafts = toDrafts([{ tool: 'nonexistent_tool', conditions: [] }])
    expect(triggersProblem(drafts, catalog)).toContain('没有工具 nonexistent_tool')
  })

  it('任意工具不能带参数条件', () => {
    const drafts = toDrafts([{ tool: '', conditions: [{ field: 'command', match: 'contains', values: ['x'] }] }])
    expect(triggersProblem(drafts, catalog)).toContain('任意工具只能选任意参数')
  })

  it('工具没有的参数不可提交', () => {
    const drafts = toDrafts([
      { tool: 'command_run', conditions: [{ field: 'url', match: 'contains', values: ['x'] }] },
    ])
    expect(triggersProblem(drafts, catalog)).toContain('command_run 没有参数 url')
  })

  it('缺值不可提交', () => {
    const drafts = toDrafts([
      { tool: 'command_run', conditions: [{ field: 'command', match: 'contains', values: [] }] },
    ])
    expect(triggersProblem(drafts, catalog)).toContain('缺少值')
  })

  it('值超上限不可提交', () => {
    const values = Array.from({ length: 31 }, (_, i) => `v${i}`)
    const text = values.join('\n')
    const drafts = toDrafts([{ tool: 'command_run', conditions: [{ field: 'command', match: 'contains', values }] }])
    expect(triggersProblem(drafts, catalog)).toContain(`至多 ${30} 个值`)
    void MAX_VALUE_RUNES
  })

  it('合法的触发条件集没有问题', () => {
    expect(triggersProblem(ok, catalog)).toBeNull()
  })
})
