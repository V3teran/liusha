import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  createWebSearchService,
  deleteWebSearchService,
  diagnoseWebSearchService,
  getWebSearch,
  reorderWebSearchServices,
  updateWebSearchService,
  type WebSearchServiceDraft,
} from '@/api/webSearch'

// 搜索服务的数据层。任何写入之后连同工具目录一起刷新：web_search 的可用性取决于有没有启用的服务。

export const webSearchKey = ['web-search'] as const

export function useWebSearch() {
  return useQuery({ queryKey: webSearchKey, queryFn: getWebSearch })
}

function useRefresh() {
  const qc = useQueryClient()
  return () => {
    void qc.invalidateQueries({ queryKey: webSearchKey })
    void qc.invalidateQueries({ queryKey: ['tools'] })
  }
}

export function useCreateWebSearchService() {
  const refresh = useRefresh()
  return useMutation({ mutationFn: (d: WebSearchServiceDraft) => createWebSearchService(d), onSettled: refresh })
}

export function useUpdateWebSearchService() {
  const refresh = useRefresh()
  return useMutation({
    mutationFn: ({ id, draft }: { id: string; draft: WebSearchServiceDraft }) => updateWebSearchService(id, draft),
    onSettled: refresh,
  })
}

export function useDeleteWebSearchService() {
  const refresh = useRefresh()
  return useMutation({ mutationFn: (id: string) => deleteWebSearchService(id), onSettled: refresh })
}

export function useReorderWebSearchServices() {
  const refresh = useRefresh()
  return useMutation({ mutationFn: (ids: string[]) => reorderWebSearchServices(ids), onSettled: refresh })
}

export function useDiagnoseWebSearchService() {
  return useMutation({
    mutationFn: (d: WebSearchServiceDraft & { id?: string }) => diagnoseWebSearchService(d),
  })
}
