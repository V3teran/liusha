import { useMemo } from 'react'
import { useSearchParams } from 'react-router-dom'
import type { ModelCallFilters } from '@/api/types'
import { useUrlPageState } from '@/hooks/useUrlPageState'

// 筛选态迁移进 URL search params（对齐 web/patterns.md「筛选/排序/分页应作为 URL state」）：
// 刷新页面、前进/后退、把链接发给同事复核，搜索词、筛选条件与翻页位置都能还原。
//
// 参数名：search / role / model / only_err / start / end / page / size，以及范围 task / conversation
// （search 与其它列表页、列表接口同名）
// （从任务或对话跳来时带着，与任务页、发现页、探索图页同一对参数）。
// offset 分页（非游标）：对齐流量/发现模块的「共 X 条 + N/M 页 + 每页条数」体验。

export interface ModelCallUrlState {
  query: string
  filters: ModelCallFilters
  page: number // 1-based
  size: number // 每页条数，PAGE_SIZE_OPTIONS 之一
  setQuery: (q: string) => void
  setFilters: (next: ModelCallFilters) => void
  setPage: (page: number) => void
  setSize: (size: number) => void
  resetFilters: () => void
}

export function useModelCallFilters(): ModelCallUrlState {
  const [searchParams, setSearchParams] = useSearchParams()

  const query = searchParams.get('search') ?? ''
  const { page, size, setPage, setSize } = useUrlPageState()
  const filters = useMemo<ModelCallFilters>(
    () => ({
      role: searchParams.get('role') ?? '',
      model: searchParams.get('model') ?? '',
      onlyErr: searchParams.get('only_err') === '1',
      start: searchParams.get('start') ?? '',
      end: searchParams.get('end') ?? '',
      task: searchParams.get('task') ?? '',
      conversation: searchParams.get('conversation') ?? '',
    }),
    [searchParams],
  )

  // 搜索框输入改写当前历史记录（打字不是导航，否则后退一格只删几个字）
  const setQuery = (q: string) => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev)
        if (q) next.set('search', q)
        else next.delete('search')
        next.delete('page') // 换搜索词回到第一页
        return next
      },
      { replace: true },
    )
  }

  const setFilters = (nextFilters: ModelCallFilters) => {
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev)
      if (nextFilters.task) next.set('task', nextFilters.task)
      else next.delete('task')
      if (nextFilters.conversation) next.set('conversation', nextFilters.conversation)
      else next.delete('conversation')
      if (nextFilters.role) next.set('role', nextFilters.role)
      else next.delete('role')
      if (nextFilters.model) next.set('model', nextFilters.model)
      else next.delete('model')
      if (nextFilters.onlyErr) next.set('only_err', '1')
      else next.delete('only_err')
      if (nextFilters.start) next.set('start', nextFilters.start)
      else next.delete('start')
      if (nextFilters.end) next.set('end', nextFilters.end)
      else next.delete('end')
      next.delete('page') // 筛选变化回到第一页
      return next
    })
  }

  // 清空 = 筛选 + 搜索词一并复位（与任务/流量页「清空筛选」同义）。必须在单次
  // setSearchParams 内完成：react-router 的函数式更新不排队，同 tick 连调两次后者覆盖前者。
  const resetFilters = () => {
    if (!query && !Object.values(filters).some(Boolean)) return
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev)
      for (const key of ['search', 'role', 'model', 'only_err', 'start', 'end', 'page', 'task', 'conversation']) next.delete(key)
      return next
    })
  }

  return { query, filters, page, size, setQuery, setFilters, setPage, setSize, resetFilters }
}
