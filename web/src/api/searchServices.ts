import { del, get, post, put } from './client'

// 搜索服务（「工具」页 web_search、code_search 详情里的「搜索服务」）：检索对象（网页 / 代码）由协议
// 决定，同一种对象的服务按顺序接入，一次检索从第一个开始，暂时不可用或接入有误就换下一个。协议
// 清单与接入要点由后端随列表给出，前端不另存一份。

/** 检索对象：web_search 检索网页，code_search 检索代码。 */
export type SearchTarget = 'web' | 'code'

/** 一种协议的接入要点：default_endpoint 为空表示没有公共地址（自建实例），必须填写。 */
export interface SearchProtocol {
  protocol: string
  target: SearchTarget
  label: string
  default_endpoint: string
  key_required: boolean
  /** 读的是给人看的结果页而不是接口：不要密钥，被识别为自动请求时暂时用不了。 */
  scraped: boolean
}

/** 一个接入的搜索服务。密钥只给有没有设置与尾号，绝不回显。 */
export interface SearchService {
  id: string
  protocol: string
  label: string
  target: SearchTarget
  endpoint: string
  /** 代理地址；空 = 直连 */
  proxy: string
  key_present: boolean
  key_last4: string
  enabled: boolean
  position: number
  updated_at: string
}

/** GET /search-services 的响应：按检索顺序的全部搜索服务 + 支持的协议。 */
export interface SearchSetup {
  services: SearchService[]
  protocols: SearchProtocol[]
}

/** 新建 / 修改的表单。修改时 api_key 留空 = 保留已存的密钥；clear_api_key 为真时清除。 */
export interface SearchServiceDraft {
  protocol: string
  endpoint: string
  proxy: string
  api_key?: string
  clear_api_key?: boolean
  enabled?: boolean
}

/**
 * 一次测试的结果：ok 为假时 failure 说明性质——unavailable 暂时不可用 / misconfigured 接入有误 /
 * query_refused 查询没被接受。
 */
export interface SearchDiagnosis {
  ok: boolean
  duration_ms: number
  result_count?: number
  titles?: string[]
  failure?: 'unavailable' | 'misconfigured' | 'query_refused'
  reason?: string
}

export function getSearchServices(): Promise<SearchSetup> {
  return get<SearchSetup>('/search-services')
}

export async function createSearchService(draft: SearchServiceDraft): Promise<SearchService> {
  return (await post<{ service: SearchService }>('/search-services', draft)).service
}

export async function updateSearchService(id: string, draft: SearchServiceDraft): Promise<SearchService> {
  return (await put<{ service: SearchService }>(`/search-services/${encodeURIComponent(id)}`, draft)).service
}

export async function deleteSearchService(id: string): Promise<void> {
  await del<{ ok: boolean }>(`/search-services/${encodeURIComponent(id)}`)
}

/** 重排：ids 是全部搜索服务（各检索对象的都在）的新顺序。 */
export async function reorderSearchServices(ids: string[]): Promise<void> {
  await put<{ ok: boolean }>('/search-services/order', { ids })
}

/** 按表单当前值测一次检索（不落库）；id 给出时，表单没填密钥就用那个服务已存的密钥。 */
export function diagnoseSearchService(draft: SearchServiceDraft & { id?: string }): Promise<SearchDiagnosis> {
  return post<SearchDiagnosis>('/search-services/diagnose', draft)
}
