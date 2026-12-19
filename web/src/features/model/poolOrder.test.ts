import { describe, expect, it } from 'vitest'
import type { PoolMemberConfig } from '@/api/types'
import { addPoolMember, groupByTier, movePoolMember, removePoolMember, sendPoolMemberToBack } from './poolOrder'

const m = (provider_code: string, tier: number): PoolMemberConfig => ({ provider_code, tier })
const tiers = (members: PoolMemberConfig[]) => members.map((x) => `${x.provider_code}:${x.tier}`).join(' ')
// 结果里的成员按顺位排：先写的顺位小。

describe('poolOrder：模型池的顺位从 1 起连续', () => {
  it('移除顺位 1 的成员后，顺位 2 的补到顺位 1', () => {
    expect(tiers(removePoolMember([m('a', 1), m('b', 2), m('c', 3)], 'a'))).toBe('b:1 c:2')
  })

  it('移除同组里的一名，其余成员的顺位不变', () => {
    expect(tiers(removePoolMember([m('a', 1), m('b', 1), m('c', 2)], 'a'))).toBe('b:1 c:2')
  })

  it('数据里留着空档时按先后分组，没有空的顺位', () => {
    expect(groupByTier([m('b', 2), m('a', 5), m('c', 2)]).map((g) => g.map((x) => x.provider_code))).toEqual([
      ['b', 'c'],
      ['a'],
    ])
  })

  it('提前一档：这一组与上一组互换，两组都挪', () => {
    expect(tiers(movePoolMember([m('a', 1), m('b', 2), m('c', 2)], 'b', -1))).toBe('b:1 c:1 a:2')
  })

  it('推后一档：这一组与下一组互换', () => {
    expect(tiers(movePoolMember([m('a', 1), m('b', 1), m('c', 2)], 'a', 1))).toBe('c:1 a:2 b:2')
  })

  it('已在最前或最后时原样返回', () => {
    const members = [m('a', 1), m('b', 2)]
    expect(movePoolMember(members, 'a', -1)).toBe(members)
    expect(movePoolMember(members, 'b', 1)).toBe(members)
    expect(movePoolMember(members, 'zzz', -1)).toBe(members)
  })

  it('放到最后一档：只挪这一名，同组的其余成员不动', () => {
    expect(tiers(sendPoolMemberToBack([m('a', 1), m('b', 1), m('c', 2)], 'b'))).toBe('a:1 c:2 b:3')
  })

  it('放到最后一档后，中间空出来的顺位合上', () => {
    expect(tiers(sendPoolMemberToBack([m('a', 1), m('b', 2), m('c', 3)], 'b'))).toBe('a:1 c:2 b:3')
  })

  it('加成员落在最后一档（新的一组）；已在池里的不加', () => {
    expect(tiers(addPoolMember([m('a', 1), m('b', 1)], 'c'))).toBe('a:1 b:1 c:2')
    expect(addPoolMember([m('a', 1)], 'a')).toEqual([m('a', 1)])
  })

  it('操作不改传入的成员表', () => {
    const members = [m('a', 1), m('b', 2), m('c', 2)]
    const before = JSON.stringify(members)
    movePoolMember(members, 'b', -1)
    removePoolMember(members, 'a')
    sendPoolMemberToBack(members, 'a')
    expect(JSON.stringify(members)).toBe(before)
  })
})
