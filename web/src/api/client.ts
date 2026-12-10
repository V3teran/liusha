/**
 * API 客户端内核：fetch 封装 + 会话过期全局拦截。
 *
 * 与 liusha Go 后端通信的统一底座——各业务域端点按域拆分在同级文件
 * （conversations/findings/traffic/credentials/tasks/logs/modelCalls/config/
 * models/settings/explorationgraph/auth），全部复用本文件的 get/post/put/patch/del
 * （单一错误解析口径）。
 *
 * 鉴权：登录会话 Cookie（liusha_session，HttpOnly）由浏览器随同源请求自动携带，
 * 前端不持有任何凭证。业务请求收到 401 = 会话失效，统一跳转登录页。
 */

/**
 * API_BASE 是后端前缀的唯一权威定义：所有请求路径一律写相对路径（/findings），
 * 前缀由此常量统一拼接——手写 '/api/...' 会双前缀 404（历史教训，见
 * explorationgraph.ts）。
 */
import { LOGIN_PATH, loginPath } from '@/lib/loginRedirect'

export const API_BASE = '/api'

/**
 * 会话失效跳登录页，带上当前页面（登录后回到这里）。仅对业务请求触发（/auth/* 自身与登录页内
 * 不跳，否则登录失败会被重定向打断）。用 replace：不留下这条已失效的历史——否则在登录页按
 * 后退会回到它、再被弹回登录页。
 */
function redirectOnSessionExpired(path: string) {
  if (path.startsWith('/auth/') || window.location.pathname.startsWith(LOGIN_PATH)) return
  window.location.replace(loginPath(window.location.pathname + window.location.search))
}

/**
 * API 错误：携带 HTTP 状态码，供调用方区分「资源不存在」(404) 与「服务故障」——
 * 两者的处置不同（前者不该提供重试）。message 形如 `GET 404: 资源不存在`，是排障格式；给人看的文案经 errorText。
 */
export class ApiError extends Error {
  readonly status: number
  /** 后端错误体里的中文原因（respondErr 单出口）；非 JSON 错误体时为空串。 */
  readonly detail: string
  /** 错误体的其它字段（如正文重复时的 existing_id）；非 JSON 错误体时为空对象。 */
  readonly body: Readonly<Record<string, unknown>>

  constructor(method: string, status: number, detail = '', body: Record<string, unknown> = {}) {
    super(`${method} ${status}${detail ? `: ${detail}` : ''}`)
    this.name = 'ApiError'
    this.status = status
    this.detail = detail
    this.body = body
  }
}

/**
 * 读请求失败后值不值得重试：网络故障与 5xx 可能是一时的；4xx 是确定的——不存在、无权限、请求不对，
 * 再发一次还是同样的结果，只会让人多等一轮。超时（408）与限流（429）例外，过一会儿可能就好了。
 */
export function retryable(e: unknown): boolean {
  if (!(e instanceof ApiError)) return true
  return e.status >= 500 || e.status === 408 || e.status === 429
}

/**
 * 请求没能到达服务（连不上、断网、被代理拒绝）：fetch 自己抛的是浏览器的英文（「Failed to fetch」
 * 「Load failed」），各浏览器还不一样，换成一句告诉人怎么办的中文。
 */
export class NetworkError extends Error {
  constructor() {
    super('连不上服务，请检查网络或服务是否在运行')
    this.name = 'NetworkError'
  }
}

/** 全部请求的出口：网络故障换成 NetworkError；调用方主动中止（AbortError）原样抛出。参数原样转给 fetch。 */
export async function apiFetch(...args: [input: string, init?: RequestInit]): Promise<Response> {
  try {
    return await fetch(...args)
  } catch (e) {
    if (e instanceof DOMException && e.name === 'AbortError') throw e
    throw new NetworkError()
  }
}

/**
 * 面向操作者的错误文案：后端给了中文原因就只展示原因；没给原因（网关层错误等）说清是哪一步失败、
 * 服务回了什么状态码；其余错误展示它自己的文案（连不上服务的是 NetworkError 的中文）。
 * 页面一律经它展示错误，不直接展示 ApiError.message（那是「GET 500: …」的排障格式）。
 */
export function errorText(e: unknown, fallback: string): string {
  if (e instanceof ApiError) return e.detail || `${fallback}（服务返回 ${e.status}）`
  return e instanceof Error && e.message ? e.message : fallback
}

/**
 * 错误响应的统一出口：后端错误体形如 {"error": "<中文消息>"}（respondErr 单出口），
 * 读取后随异常抛出——调用方 catch 到的 message 直接可展示，不再丢成 "GET /x → 500"。
 * 响应体非 JSON / 读取失败时回退状态码文本。
 * 401（会话失效）在抛错前先全局跳转登录页。
 */
export async function raise(res: Response, method: string, path: string): Promise<never> {
  if (res.status === 401) redirectOnSessionExpired(path)
  let detail = ''
  let body: Record<string, unknown> = {}
  try {
    const parsed: unknown = await res.json()
    if (parsed && typeof parsed === 'object') {
      body = parsed as Record<string, unknown>
      if (typeof body.error === 'string') detail = body.error
    }
  } catch {
    /* 错误体不是 JSON（网关层错误等），回退状态码 */
  }
  throw new ApiError(method, res.status, detail, body)
}

/**
 * 发起 GET 请求。
 * 导出供 config.ts 等同源模块复用（单一错误口径，不各自再拼请求）。
 */
export async function get<T>(path: string): Promise<T> {
  const res = await apiFetch(API_BASE + path)
  if (!res.ok) await raise(res, 'GET', path)
  return res.json()
}

/**
 * 发起 POST 请求（JSON body 可选）。
 * 注意：/conversations/:id/messages 有 409 busy 特例语义，单独在 conversations.ts 实现。
 */
export async function post<T>(path: string, body?: unknown): Promise<T> {
  const res = await apiFetch(API_BASE + path, {
    method: 'POST',
    headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (!res.ok) await raise(res, 'POST', path)
  return res.json()
}

/**
 * 发起 PUT 请求（JSON body），配置管理页 upsert-by-code 用。
 */
export async function put<T>(path: string, body?: unknown): Promise<T> {
  const res = await apiFetch(API_BASE + path, {
    method: 'PUT',
    headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (!res.ok) await raise(res, 'PUT', path)
  return res.json()
}

/**
 * 发起 PATCH 请求（单字段/局部更新，如 agent 改能力档）。
 */
export async function patch<T>(path: string, body?: unknown): Promise<T> {
  const res = await apiFetch(API_BASE + path, {
    method: 'PATCH',
    headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (!res.ok) await raise(res, 'PATCH', path)
  return res.json()
}

/**
 * 发起 DELETE 请求。
 * 注意：DELETE /conversations/:id 有 409 哨兵特例语义，单独在 conversations.ts 实现。
 */
export async function del<T>(path: string): Promise<T> {
  const res = await apiFetch(API_BASE + path, { method: 'DELETE' })
  if (!res.ok) await raise(res, 'DELETE', path)
  // 204 无响应体：解析空体会抛异常，把已成功的删除误报成失败。
  if (res.status === 204) return undefined as T
  return res.json()
}
