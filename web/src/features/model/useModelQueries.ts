import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  listProviders,
  saveProvider,
  deleteProvider,
  listPools,
  savePool,
  clearPool,
  getRetrievalModel,
  saveRetrievalModel,
  clearRetrievalKey,
  diagnoseRetrievalModel,
  diagnoseProvider,
  listProviderModels,
} from '@/api/models'
import { ROLE_DEFAULT, type ProviderConfig, type RetrievalModelDraft, type PoolMemberConfig } from '@/api/types'
import { conversationKeys } from '@/features/conversation/useConversationQueries'

// 模型配置数据层：统一走 React Query（对齐凭证库/流量模块的 useXxxQueries 模式）。
// providers 缓存由「对话模型」「模型池」两个分区共享，任一写操作 invalidate 后两边同步刷新。

export const modelKeys = {
  providers: ['models', 'providers'] as const,
  pools: ['models', 'pools'] as const,
  retrieval: ['models', 'retrieval'] as const,
}

/** 检索模型配置（单行；保存/清除后同步失效知识库状态缓存——检索方式随密钥切换）。 */
export function useRetrievalModel() {
  return useQuery({
    queryKey: modelKeys.retrieval,
    queryFn: getRetrievalModel,
  })
}

export function useSaveRetrievalModel() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (p: RetrievalModelDraft) => saveRetrievalModel(p),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['models'] })
      void qc.invalidateQueries({ queryKey: ['corpus', 'status'] })
    },
  })
}

export function useClearRetrievalKey() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () => clearRetrievalKey(),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['models'] })
      void qc.invalidateQueries({ queryKey: ['corpus', 'status'] })
    },
  })
}

/** 检索模型实测（表单当前值，api_key 留空测已存密钥）；结果由调用方就地渲染，不进缓存。 */
export function useDiagnoseRetrievalModel() {
  return useMutation({
    mutationFn: (p: RetrievalModelDraft & { api_key?: string }) => diagnoseRetrievalModel(p),
  })
}

/** 测试连接（表单当前值）；结果由调用方就地渲染并回填表单，不进缓存。 */
export function useDiagnoseProvider() {
  return useMutation({ mutationFn: diagnoseProvider })
}

/** 拉取上游模型列表（表单当前值）；结果只供选择默认模型，不进缓存。 */
export function useListProviderModels() {
  return useMutation({ mutationFn: listProviderModels })
}

/** 全量 provider（含 disabled，模型池成员选择器一次拉全）。 */
export function useProviders() {
  return useQuery({
    queryKey: modelKeys.providers,
    queryFn: listProviders,
  })
}

/** 模型池全景：每个调用者角色 → 有序成员。 */
export function usePools() {
  return useQuery({
    queryKey: modelKeys.pools,
    queryFn: listPools,
  })
}

/** 模型配置变化还会影响助手选项。重置会取消未完成的首轮查询，避免旧响应重新变成有效缓存。 */
function useInvalidateModels() {
  const qc = useQueryClient()
  return () => {
    void qc.invalidateQueries({ queryKey: ['models'] })
    void qc.resetQueries({ queryKey: conversationKeys.assistantModels })
  }
}

/** upsert provider（新建 POST / 编辑 PUT-by-key）。 */
export function useSaveProvider() {
  const invalidate = useInvalidateModels()
  return useMutation({
    mutationFn: ({ provider, isNew }: { provider: ProviderConfig; isNew: boolean }) =>
      saveProvider(provider, isNew),
    onSuccess: invalidate,
  })
}

/** 删除 provider（仍在模型池中时服务端返回冲突原因）。 */
export function useDeleteProvider() {
  const invalidate = useInvalidateModels()
  return useMutation({
    mutationFn: (key: string) => deleteProvider(key),
    onSuccess: invalidate,
  })
}

/**
 * 整份替换一个角色的模型池。乐观更新：onMutate 先写缓存让列表即时反映（改一处顺位、加一名
 * 成员都立刻可见），失败回滚快照，成功后 invalidate 拉权威值。
 */
type PoolVars = { role: string; members: PoolMemberConfig[] }

export function useSavePool() {
  const qc = useQueryClient()
  return useMutation<void, Error, PoolVars, { prev: unknown }>({
    mutationFn: async ({ role, members }: PoolVars) => {
      if (members.length === 0) await clearPool(role)
      else await savePool(role, members)
    },
    onMutate: async ({ role, members }) => {
      await qc.cancelQueries({ queryKey: modelKeys.pools })
      const prev = qc.getQueryData(modelKeys.pools)
      qc.setQueryData(modelKeys.pools, (old: unknown) => {
        const cur = old as { pools?: { role: string; members: PoolMemberConfig[] }[] } | undefined
        if (!cur?.pools) return old
        const pools = cur.pools.map((p) => (p.role === role ? { ...p, members } : p))
        return { ...cur, pools }
      })
      return { prev }
    },
    onSuccess: (_data, { role }) => {
      if (role === 'assistant' || role === ROLE_DEFAULT) {
        void qc.resetQueries({ queryKey: conversationKeys.assistantModels })
      }
    },
    onError: (_e, _v, ctx) => {
      if (ctx?.prev !== undefined) qc.setQueryData(modelKeys.pools, ctx.prev)
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: modelKeys.pools })
    },
  })
}
