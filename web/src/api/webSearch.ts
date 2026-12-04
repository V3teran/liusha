import { del, get, post, put } from './client'

// 网页检索的搜索服务（「工具」页 web_search 详情里的「搜索服务」）：按顺序接入，一次检索从第一个
// 开始，暂时不可用或接入有误就换下一个。协议清单与接入要点由后端随列表给出，前端不另存一份。

/** 一种协议的接入要点：default_endpoint 为空表示没有公共地址（自建实例），必须填写。 */
export interface WebSearchProtocol {
  protocol: string
  label: string
  default_endpoint: string
  key_required: boolean
}

/** 一个接入的搜索服务。密钥只给有没有设置与尾号，绝不回显。 */
export interface WebSearchService {
  id: string
  protocol: string
  label: string
  endpoint: string
  key_present: boolean
  key_last4: string
  enabled: boolean
  position: number
  updated_at: string
}

/** GET /web-search 的响应：按检索顺序的搜索服务 + 支持的协议。 */
export interface WebSearchSetup {
  services: WebSearchService[]
  protocols: WebSearchProtocol[]
}

/** 新建 / 修改的表单。修改时 api_key 留空 = 保留已存的密钥；clear_api_key 为真时清除。 */
export interface WebSearchServiceDraft {
  protocol: string
  endpoint: string
  api_key?: string
  clear_api_key?: boolean
  enabled?: boolean
}

/**
 * 一次测试的结果：ok 为假时 failure 说明性质——unavailable 暂时不可用 / misconfigured 接入有误 /
 * query_refused 查询没被接受。
 */
export interface WebSearchDiagnosis {
  ok: boolean
  duration_ms: number
  result_count?: number
  titles?: string[]
  failure?: 'unavailable' | 'misconfigured' | 'query_refused'
  reason?: string
}

export function getWebSearch(): Promise<WebSearchSetup> {
  return get<WebSearchSetup>('/web-search')
}

export async function createWebSearchService(draft: WebSearchServiceDraft): Promise<WebSearchService> {
  return (await post<{ service: WebSearchService }>('/web-search/services', draft)).service
}

export async function updateWebSearchService(id: string, draft: WebSearchServiceDraft): Promise<WebSearchService> {
  return (await put<{ service: WebSearchService }>(`/web-search/services/${encodeURIComponent(id)}`, draft)).service
}

export async function deleteWebSearchService(id: string): Promise<void> {
  await del<{ ok: boolean }>(`/web-search/services/${encodeURIComponent(id)}`)
}

export async function reorderWebSearchServices(ids: string[]): Promise<void> {
  await put<{ ok: boolean }>('/web-search/order', { ids })
}

/** 按表单当前值测一次检索（不落库）；id 给出时，表单没填密钥就用那个服务已存的密钥。 */
export function diagnoseWebSearchService(draft: WebSearchServiceDraft & { id?: string }): Promise<WebSearchDiagnosis> {
  return post<WebSearchDiagnosis>('/web-search/diagnose', draft)
}
