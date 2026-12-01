import { describe, expect, it } from 'vitest'
import type { ColumnDef } from '@tanstack/react-table'
import { DESKTOP_TABLE_BUDGET, totalColumnWidth } from '@/lib/tableLayout'
import { buildTaskColumns } from '@/features/tasks/taskColumns'
import { findingColumns } from '@/features/finding/findingColumns'
import { buildTrafficColumns } from '@/features/traffic/trafficColumns'
import { buildModelCallColumns } from '@/features/model-calls/modelCallColumns'
import { buildAuditColumns } from '@/features/audit/auditColumns'
import { buildCredentialColumns } from '@/features/credential/credentialColumns'
import { corpusColumns, corpusHitColumns } from '@/features/corpus/corpusColumns'

// 列表表格的设计宽度（各列 columnDef.size 之和）不超出 1440 桌面视口的内容区：在这个宽度上
// 全部列完整显示、不出横向滚动；更窄时才进入「锁像素横向滚动」（见 lib/tableLayout）。
// 发现表曾超出 24px，1440 下最右的「详情」列被挤出可视区。

const width = (cols: ColumnDef<never, unknown>[]) => totalColumnWidth(cols.map((c) => c.size ?? 1))

const tables: Array<[string, ColumnDef<never, unknown>[]]> = [
  ['任务', buildTaskColumns(0) as never],
  ['发现', findingColumns as never],
  ['代理流量（含主机列）', buildTrafficColumns(true) as never],
  ['模型调用（含 provider 列）', buildModelCallColumns(true) as never],
  ['操作审计', buildAuditColumns() as never],
  ['凭证库', buildCredentialColumns() as never],
  ['知识库', corpusColumns as never],
  ['知识库检索结果', corpusHitColumns as never],
]

describe('列表表格的设计宽度', () => {
  it.each(tables)('%s表在 1440 桌面视口内完整放下', (_name, cols) => {
    expect(width(cols)).toBeLessThanOrEqual(DESKTOP_TABLE_BUDGET)
  })
})
