import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  createSearchService,
  deleteSearchService,
  diagnoseSearchService,
  getSearchServices,
  reorderSearchServices,
  updateSearchService,
  type SearchServiceDraft,
} from '@/api/searchServices'

// 搜索服务的数据层。任何写入之后连同工具目录一起刷新：检索工具的可用性取决于有没有启用的服务。

export const searchServicesKey = ['search-services'] as const

export function useSearchServices() {
  return useQuery({ queryKey: searchServicesKey, queryFn: getSearchServices })
}

function useRefresh() {
  const qc = useQueryClient()
  return () => {
    void qc.invalidateQueries({ queryKey: searchServicesKey })
    void qc.invalidateQueries({ queryKey: ['tools'] })
  }
}

export function useCreateSearchService() {
  const refresh = useRefresh()
  return useMutation({ mutationFn: (d: SearchServiceDraft) => createSearchService(d), onSettled: refresh })
}

export function useUpdateSearchService() {
  const refresh = useRefresh()
  return useMutation({
    mutationFn: ({ id, draft }: { id: string; draft: SearchServiceDraft }) => updateSearchService(id, draft),
    onSettled: refresh,
  })
}

export function useDeleteSearchService() {
  const refresh = useRefresh()
  return useMutation({ mutationFn: (id: string) => deleteSearchService(id), onSettled: refresh })
}

export function useReorderSearchServices() {
  const refresh = useRefresh()
  return useMutation({ mutationFn: (ids: string[]) => reorderSearchServices(ids), onSettled: refresh })
}

export function useDiagnoseSearchService() {
  return useMutation({
    mutationFn: (d: SearchServiceDraft & { id?: string }) => diagnoseSearchService(d),
  })
}
