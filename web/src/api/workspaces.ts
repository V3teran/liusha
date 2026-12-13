/**
 * 工作空间域 API 客户端（/workspaces）。
 *
 * 工作区 = 各任务在沙箱内产生与使用的文件（顶层目录即任务）。路径全部相对
 * 工作区根；二进制文件以 base64 传输（binary 标记，前端禁用编辑）；
 * 下载走 raw 通道（文件原样 / 目录 zip），同源 fetch 自动携带会话 Cookie。
 */

import { API_BASE, apiFetch, del, get, raise } from './client'

export interface WorkspaceEntry {
  path: string
  depth: number
  size: number
  is_dir: boolean
  mod_time: string
  /** 显示名：批次目录 = 批次标题，任务目录 = 任务目标；其余目录与文件没有。 */
  label?: string
}

export interface WorkspaceFile {
  path: string
  binary: boolean
  content: string
  size: number
  truncated: boolean
  mod_time: string
}

/** 工作区文件树：条目 + 连不上的沙盒（它们的文件暂缺在树里，不是文件没了）。 */
export interface WorkspaceTree {
  entries: WorkspaceEntry[]
  unreachable: string[]
}

/**
 * 整棵工作区文件树。任务的文件在它所属的沙盒上，树是各台沙盒合并出来的：某台此刻连不上时
 * 树照常给出其余各台的，连不上的名字在 unreachable 里。
 */
export async function getWorkspaceTree(): Promise<WorkspaceTree> {
  const got = await get<{ entries: WorkspaceEntry[]; unreachable?: string[] | null }>('/workspaces/tree')
  return { entries: got.entries ?? [], unreachable: got.unreachable ?? [] }
}

export async function getWorkspaceFile(path: string): Promise<WorkspaceFile> {
  return get(`/workspaces/content?path=${encodeURIComponent(path)}`)
}

/** 创建/覆盖文件（data 为原始字节；二进制安全）。失败抛 ApiError，带着服务端的原因。 */
export async function putWorkspaceFile(path: string, data: Uint8Array): Promise<void> {
  const rel = `/workspaces/content?path=${encodeURIComponent(path)}`
  const res = await apiFetch(API_BASE + rel, { method: 'PUT', body: data as BodyInit })
  if (!res.ok) await raise(res, 'PUT', rel)
}

/**
 * 新建文件（独占创建：同名文件或目录已存在时后端回 409、原文件不动）。
 * 失败抛 ApiError，调用方据 status 区分重名与其它失败。
 */
export async function createWorkspaceFile(path: string, data: Uint8Array): Promise<void> {
  const rel = `/workspaces/content?path=${encodeURIComponent(path)}`
  const res = await apiFetch(API_BASE + rel, { method: 'POST', body: data as BodyInit })
  if (!res.ok) await raise(res, 'POST', rel)
}

/** 创建目录（父目录自动创建）。 */
export async function mkdirWorkspace(path: string): Promise<void> {
  const rel = `/workspaces/content?path=${encodeURIComponent(path)}&dir=1`
  const res = await apiFetch(API_BASE + rel, { method: 'PUT' })
  if (!res.ok) await raise(res, 'PUT', rel)
}

export async function deleteWorkspacePath(path: string): Promise<void> {
  await del(`/workspaces?path=${encodeURIComponent(path)}`)
}

/** 下载（文件原样；目录 zip）。同源 fetch 自动携带会话 Cookie。 */
export async function downloadWorkspacePath(path: string): Promise<void> {
  const rel = `/workspaces/raw?path=${encodeURIComponent(path)}`
  const res = await apiFetch(API_BASE + rel)
  if (!res.ok) await raise(res, 'GET', rel)
  const blob = await res.blob()
  const base = path.split('/').pop() || path
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = base
  a.click()
  URL.revokeObjectURL(url)
}
