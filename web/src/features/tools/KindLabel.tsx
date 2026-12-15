import type { ToolKind } from '@/api/types'
import { KIND_LABEL } from './toolMeta'

// 种类的文字标注：内部函数 / 外部 CLI。只区分「是哪一类」，不表达好坏，也不着色——工具列表按种类
// 分组、详情头部只有这一处标注，读文字就够了。
export function KindLabel({ kind }: { kind: ToolKind }) {
  return <span className="text-xs text-text-tertiary">{KIND_LABEL[kind]}</span>
}
