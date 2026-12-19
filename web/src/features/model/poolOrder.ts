import type { PoolMemberConfig } from '@/api/types'

// 模型池的顺位是从 1 起、不留空档的次序：每个顺位是一组并行的成员，顺位小的先用。池页面上的
// 每个操作都经这里算出整份新成员表再提交（PUT /models/pools/:role 整份替换一个角色的池）。
//
// 操作按「组」做，不直接改成员身上的顺位数字：此前移除顺位 1 的成员后，顺位 2 的留在原处，
// 页面上留下一个配不了的空「顺位 1」；上移、下移也只把相邻的一组挪过来并成一组。

/** 按顺位分好组的成员：下标即顺位减一，同一顺位内保持传入的次序。 */
type TierGroups = PoolMemberConfig[][]

export function groupByTier(members: PoolMemberConfig[]): TierGroups {
  const tiers = [...new Set(members.map((m) => m.tier))].sort((a, b) => a - b)
  return tiers.map((tier) => members.filter((m) => m.tier === tier))
}

/** 组还原成成员表：顺位按组的位置重新编号，从 1 起、不留空档。 */
function fromGroups(groups: TierGroups): PoolMemberConfig[] {
  return groups.flatMap((group, i) => group.map((m) => ({ ...m, tier: i + 1 })))
}

/** 移除一名成员：它那一组空了就撤掉这一组，后面的顺位往前补上。 */
export function removePoolMember(members: PoolMemberConfig[], code: string): PoolMemberConfig[] {
  const rest = groupByTier(members)
    .map((group) => group.filter((m) => m.provider_code !== code))
    .filter((group) => group.length > 0)
  return fromGroups(rest)
}

/**
 * 把一名成员所在的组与相邻的一组互换顺位（direction：-1 提前一档，1 推后一档）——顺位是组，
 * 不是单个成员的名次，同组的其余成员跟着走。已经在最前或最后时原样返回。
 */
export function movePoolMember(members: PoolMemberConfig[], code: string, direction: -1 | 1): PoolMemberConfig[] {
  const groups = groupByTier(members)
  const from = groups.findIndex((group) => group.some((m) => m.provider_code === code))
  const to = from + direction
  if (from < 0 || to < 0 || to >= groups.length) return members
  const neighbor = groups[to]
  groups[to] = groups[from]
  groups[from] = neighbor
  return fromGroups(groups)
}

/** 把一名成员放到最后一档：它离开原来那一组，自成新的一组；同组的其余成员不动。 */
export function sendPoolMemberToBack(members: PoolMemberConfig[], code: string): PoolMemberConfig[] {
  const member = members.find((m) => m.provider_code === code)
  if (!member) return members
  const rest = removePoolMember(members, code)
  return [...rest, { ...member, tier: groupByTier(rest).length + 1 }]
}

/** 加一名成员：落在最后一档（新的一组）——加进来先是备份，往上挪由人决定。已在池里的不加。 */
export function addPoolMember(members: PoolMemberConfig[], code: string): PoolMemberConfig[] {
  if (members.some((m) => m.provider_code === code)) return members
  return [...members, { provider_code: code, tier: groupByTier(members).length + 1 }]
}
