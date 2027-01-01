import { useState } from 'react'
import { keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { getFinding, listFindings, updateFindingTriage } from '@/api/findings'
import type { FindingFilters, FindingRow } from '@/api/types'

// 发现台账数据层：统一走 React Query（对齐流量模块 useTrafficQueries 的模式）。
// query key 含 filters + page + size：任一变化即视为新查询，过期请求的结果自动被丢弃。
// placeholderData: keepPreviousData 让筛选/翻页时旧数据先留屏，不必每次整表闪骨架。

export const findingKeys = {
  list: (filters: FindingFilters, page: number, size: number) => ['findings', 'list', filters, page, size] as const,
  detail: (id: string) => ['findings', 'detail', id] as const,
}

/** 分页列表：吃筛选 + page 号 + 每页条数（offset 分页，seq desc）。 */
export function useFindingList(filters: FindingFilters, page: number, size: number) {
  return useQuery({
    queryKey: findingKeys.list(filters, page, size),
    queryFn: () => listFindings({ ...filters, page, size }),
    placeholderData: keepPreviousData,
  })
}

/** 单条发现（详情抽屉）。id 为空不发请求。 */
export function useFindingDetail(id: string) {
  return useQuery({
    queryKey: findingKeys.detail(id),
    queryFn: () => getFinding(id),
    enabled: id !== '',
  })
}

export type Triage = { finding: FindingRow; status: string; severity: string; note: string }

export function useSaveTriage() {
  const client = useQueryClient()
  const [savingIds, setSavingIds] = useState<string[]>([])
  const { mutateAsync } = useMutation({
    mutationFn: ({ finding, status, severity, note }: Triage) => updateFindingTriage(finding.id, status, severity, note),
    onSuccess: async ({ status, severity, triage_note, triaged_at }, { finding }) => {
      // 列表行先打开时，旧详情请求可能还在路上，不能让它盖掉保存回执。
      const queryKey = findingKeys.detail(finding.id)
      await client.cancelQueries({ queryKey })
      // PATCH 不含关联信息。只回写处置字段；详情尚未加载时，以提交时的列表行为底。
      client.setQueryData<FindingRow>(queryKey, (prev) => ({
        ...(prev ?? finding), status, severity, triage_note, triaged_at,
      }))
      void client.invalidateQueries({ queryKey: ['findings'], predicate: (q) => q.queryKey[1] !== 'detail' })
    },
  })
  // 点击当次就锁住表单，不等异步的查询通知；切换条目后仍按各自的保存进度解锁。
  const save = async (payload: Triage) => {
    setSavingIds((ids) => [...ids, payload.finding.id])
    try {
      return await mutateAsync(payload)
    } finally {
      setSavingIds((ids) => ids.filter((id) => id !== payload.finding.id))
    }
  }
  return { save, savingIds }
}
