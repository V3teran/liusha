import type { ToolAvailability, ToolKind } from '@/api/types'

// 工具种类展示标签（后端枚举值不变，仅前端呈现）。
//   - function：进程内原生函数工具（内部工具集）
//   - cli     ：外置 CLI 工具白名单（外部工具集）
export const KIND_LABEL: Record<ToolKind, string> = {
  function: '内部工具',
  cli: '外部工具',
}

// 不可用的原因（短标签，列表与选择器的角标用；可用时不标）。
export const UNAVAILABLE_LABEL: Record<Exclude<ToolAvailability, 'available'>, string> = {
  not_installed: '未安装',
  not_connected: '未接入',
}

// 不可用的完整说明（详情与悬停提示用）。
export const UNAVAILABLE_HINT: Record<Exclude<ToolAvailability, 'available'>, string> = {
  not_installed: '沙盒未安装',
  not_connected: '没有接入搜索服务',
}

/** 工具不可用时返回原因；可用或状态未知时返回 null。 */
export function unavailable(t: { availability?: ToolAvailability | null }): Exclude<ToolAvailability, 'available'> | null {
  return t.availability && t.availability !== 'available' ? t.availability : null
}

// 分类展示名：后端下发的分类显示名，缺省回落分类码（空值给占位符）。
export function categoryLabel(t: { category: string; category_name?: string }): string {
  return t.category_name || t.category || '未分类'
}
