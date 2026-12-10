import { useEffect, useState } from 'react'
import { keepPreviousData, useQuery, useQueryClient } from '@tanstack/react-query'
import { listAgentsPaged, listScenariosPaged, listSkillsPaged } from '@/api/config'
import type { AgentListItem, ScenarioListItem, SkillListItem } from '@/api/types'
import { DEFAULT_PAGE_SIZE } from '@/lib/pageSize'
import { useDebouncedSearchState } from '@/hooks/useDebouncedSearch'
import { errorText } from '@/api/client'


// usePagedQueryState 是分页列表的页码/条数/搜索词状态机（Agent/Skill 两页共用）：
//   - 搜索词防抖生效后回到第 1 页（防逐键请求）；
//   - 换每页条数回到第 1 页（否则「第 3 页 · 100 条/页」可能落在数据末尾之外）；
//   - 总页数缩水（删末页最后一项）时夹紧页码。
function usePagedQueryState() {
  const [page, setPageRaw] = useState(1)
  const [size, setSizeRaw] = useState(DEFAULT_PAGE_SIZE)
  const [query, setQuery] = useState('')
  const search = useDebouncedSearchState(query)

  // 换了生效的词回到第 1 页（防逐键请求）
  useEffect(() => {
    setPageRaw(1)
  }, [search.debounced])

  const setSize = (next: number) => {
    setSizeRaw(next)
    setPageRaw(1)
  }

  return { page, setPageRaw, size, setSize, query, setQuery, search }
}

export interface PagedListHandle<T> {
  rows: T[]
  total: number
  totalPages: number
  page: number // 1-based
  setPage: (p: number) => void
  size: number
  setSize: (size: number) => void
  query: string
  setQuery: (q: string) => void
  /** 回车：输入框里有还没生效的词（防抖没到）就让它现在生效 */
  search: () => void
  /** 按生效的词重取当前这一页 */
  refresh: () => void
  loading: boolean
  error: string
  reload: () => void // 保存/删除后重取当前页（失效广播，命中缓存的页立即回填）
}

// useResourcePagedList 把「分页状态机 + React Query」拼成列表句柄：queryKey 含
// (page, size, q)，任一变化即新查询、过期响应由 RQ 丢弃；keepPreviousData 让筛选/翻页时旧数据先留屏。
// reload 走 invalidateQueries——写路径（保存/删除）后失效该资源全部页缓存。
function useResourcePagedList<T>(
  resource: 'agents' | 'skills' | 'scenarios',
  fetchPage: (page: number, size: number, q: string) => Promise<{ items: T[]; total: number }>,
): PagedListHandle<T> {
  const qc = useQueryClient()
  const { page, setPageRaw, size, setSize, query, setQuery, search } = usePagedQueryState()

  const q = useQuery({
    queryKey: [resource, 'list', page, size, search.debounced],
    queryFn: () => fetchPage(page, size, search.debounced),
    placeholderData: keepPreviousData,
  })
  // 回车：有还没生效的词就不等防抖、现在生效
  const searchNow = () => {
    if (search.pending) search.flush()
  }

  const total = q.data?.total ?? 0
  const totalPages = Math.max(1, Math.ceil(total / size))

  // 删除末页最后一项后总页数缩水，夹紧页码触发重取。
  useEffect(() => {
    if (page > totalPages) setPageRaw(totalPages)
  }, [page, totalPages])

  return {
    rows: q.data?.items ?? [],
    total,
    totalPages,
    page,
    setPage: setPageRaw,
    size,
    setSize,
    query,
    setQuery,
    search: searchNow,
    refresh: () => {
      void q.refetch()
    },
    loading: q.isFetching,
    error: q.error ? errorText(q.error, '加载失败') : '',
    reload: () => {
      void qc.invalidateQueries({ queryKey: [resource] })
    },
  }
}

/** 智能体分页列表（智能体页）：React Query 取数（对齐 traffic/finding 等域的统一模式）。 */
export function useAgentsPagedList(): PagedListHandle<AgentListItem> {
  return useResourcePagedList<AgentListItem>('agents', async (page, size, q) => {
    const res = await listAgentsPaged(page, size, q)
    return { items: res.agents, total: res.total }
  })
}

/** 技能分页列表（技能页）：React Query 取数（对齐 traffic/finding 等域的统一模式）。 */
export function useSkillsPagedList(): PagedListHandle<SkillListItem> {
  return useResourcePagedList<SkillListItem>('skills', async (page, size, q) => {
    const res = await listSkillsPaged(page, size, q)
    return { items: res.skills, total: res.total }
  })
}

/** 场景分页列表（场景页）。 */
export function useScenariosPagedList(): PagedListHandle<ScenarioListItem> {
  return useResourcePagedList<ScenarioListItem>('scenarios', async (page, size, q) => {
    const res = await listScenariosPaged(page, size, q)
    return { items: res.scenarios, total: res.total }
  })
}
