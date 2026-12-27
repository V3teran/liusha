import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { getTaskDetail, getTaskEndings, getTaskRun, getTaskUsage, listTasks } from '@/api/tasks'
import type { TaskFilters } from '@/api/types'
import { getTaskSettlement } from '@/api/explorationgraph'

// 任务模块 React Query hooks（对齐 useTrafficQueries 约定）：
// queryKey 含 filters+page+size → 任一变化即新查询，过期请求自动被丢弃；
// keepPreviousData 让筛选/翻页时旧数据先留屏不闪骨架。

export const taskKeys = {
  list: (filters: TaskFilters, page: number, size: number) => ['tasks', 'list', filters, page, size] as const,
  detail: (id: string | null) => ['tasks', 'detail', id] as const,
  usage: (id: string | null) => ['tasks', 'usage', id] as const,
  run: (id: string | null) => ['tasks', 'run', id] as const,
  settlement: (id: string, live: boolean) => ['tasks', 'settlement', id, live] as const,
  endings: (id: string) => ['tasks', 'endings', id] as const,
}

/** 任务列表。列表里有 active 任务时 15s 轮询（进度/状态自动前进），否则静态。 */
export function useTaskList(filters: TaskFilters, page: number, size: number) {
  return useQuery({
    queryKey: taskKeys.list(filters, page, size),
    queryFn: () => listTasks(page, size, filters),
    placeholderData: keepPreviousData,
    refetchInterval: (query) => {
      const items = query.state.data?.items
      return items?.some((t) => t.status === 'active') ? 15_000 : false
    },
  })
}

/** 单任务详情（详情板）。id 为 null（未选中）不发请求。 */
export function useTaskDetail(id: string | null) {
  return useQuery({
    queryKey: taskKeys.detail(id),
    queryFn: () => getTaskDetail(id!),
    enabled: id != null,
    refetchInterval: (query) => (query.state.data?.status === 'active' ? 10_000 : false),
  })
}

/**
 * 任务的用量合计。id 为 null 不发请求；live（任务进行中）时 10s 轮询，结束后静态。
 */
export function useTaskUsage(id: string | null, live: boolean) {
  return useQuery({
    queryKey: taskKeys.usage(id),
    queryFn: () => getTaskUsage(id!),
    enabled: id != null,
    refetchInterval: live ? 10_000 : false,
  })
}

/**
 * 任务当前存活的一轮 run（谁在跑它）。只在任务进行中查，10s 刷新：暂停后继续、停机续跑时
 * 下一轮可能落到另一个副本上。
 */
export function useTaskRun(id: string | null, live: boolean) {
  return useQuery({
    queryKey: taskKeys.run(id),
    queryFn: () => getTaskRun(id!),
    enabled: id != null && live,
    refetchInterval: live ? 10_000 : false,
  })
}

/** 任务的结算：任务进行中 10s 刷新一次（此刻的账），结束后静态。 */
export function useTaskSettlement(id: string, live: boolean) {
  return useQuery({
    queryKey: taskKeys.settlement(id, live),
    staleTime: 0,
    queryFn: () => getTaskSettlement(id),
    refetchInterval: live ? 10_000 : false,
  })
}

export function useTaskEndings(id: string) {
  return useQuery({
    queryKey: taskKeys.endings(id),
    queryFn: () => getTaskEndings(id),
    staleTime: 0,
  })
}

/** 「新建任务」mutation key（组件内 useMutation 直用 createTasks，此导出供列表失效）。 */
export const TASK_LIST_KEY = ['tasks', 'list'] as const
