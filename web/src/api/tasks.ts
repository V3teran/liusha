/**
 * 任务模块域 API 客户端（GET/POST /tasks：列表筛选分页 + 单任务详情 + 批量/定时下发）
 *
 * 复用 client.ts 的 fetch 封装（同源携带会话 Cookie）。
 */

import { API_BASE, apiFetch, get, patch, post } from './client'
import type { Settlement, SettlementItem } from './explorationgraph'
import type {
  TaskCreateRequest,
  TaskCreateResponse,
  TaskFilters,
  TaskListResponse,
  TaskRun,
  TaskSummary,
  TaskUsage,
} from './types'

export interface TaskEndingRecord {
  ending_id: string
  task_id: string
  status: 'completed' | 'aborted'
  ending: Exclude<TaskSummary['ending'], ''>
  ending_note: string
  ended_at: string
  outstanding: Settlement['outstanding'] | null
  disputed: SettlementItem[] | null
  wrap_up_objection: string | null
}

export async function getTaskEndings(id: string): Promise<TaskEndingRecord[]> {
  const { items } = await get<{ items: TaskEndingRecord[] }>(`/tasks/${encodeURIComponent(id)}/endings`)
  return items
}

/** 任务列表（筛选 + 分页），对齐 listTraffic 形态。 */
export async function listTasks(
  page = 1,
  size = 0,
  filters?: Partial<TaskFilters>,
): Promise<TaskListResponse> {
  const params = new URLSearchParams()
  if (filters?.task) params.set('task', filters.task)
  if (filters?.conversation) params.set('conversation', filters.conversation)
  if (filters?.source) params.set('source', filters.source)
  if (filters?.status) params.set('status', filters.status)
  if (filters?.search) params.set('search', filters.search)
  if (filters?.since) params.set('since', filters.since)
  if (filters?.until) params.set('until', filters.until)
  if (page > 1) params.set('page', String(page))
  if (size > 0) params.set('size', String(size))
  const q = params.toString()
  return get<TaskListResponse>(`/tasks${q ? '?' + q : ''}`)
}

/** 单任务详情（详情板）。 */
export async function getTaskDetail(id: string): Promise<TaskSummary> {
  return get<TaskSummary>(`/tasks/${encodeURIComponent(id)}`)
}

/** 任务的用量合计（LLM / 工具调用与耗时）。 */
export async function getTaskUsage(id: string): Promise<TaskUsage> {
  return get<TaskUsage>(`/tasks/${encodeURIComponent(id)}/usage`)
}

/** 任务当前存活的一轮 run；没有存活的 run（任务已结束、暂停后已退出、停驻）时为 null。 */
export async function getTaskRun(id: string): Promise<TaskRun | null> {
  const res = await get<{ run: TaskRun | null }>(`/tasks/${encodeURIComponent(id)}/run`)
  return res.run
}

/** 「新建任务」下发：cron 空 = 立即（1 assignment → N task → N 对话）；非空 = 定时模板。 */
export async function createTasks(req: TaskCreateRequest): Promise<TaskCreateResponse> {
  return post<TaskCreateResponse>('/tasks', req)
}

/** 任务行操作：pause=原地暂停（保留状态）/ resume=继续 / stop=停止（终态）。
 *  三个操作都只写任务行，运行中的循环按行观察；stop 与对话页「停止」同链路。 */
export async function controlTask(taskId: string, action: 'pause' | 'resume' | 'stop'): Promise<void> {
  const res = await apiFetch(`${API_BASE}/tasks/${taskId}/control`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ action }),
  })
  if (!res.ok) throw new Error(`POST ${res.status}: ${(await res.json().catch(() => ({}))).error ?? '操作失败'}`)
}

// ── 运行中引导：只作用于进行中（含暂停中）的任务，已结束 409（在对话里续接）。 ──

/** 调整目标：未开始的规划动作撤回、按新目标重新规划；返回更新后的任务。 */
export async function adjustTaskGoal(taskId: string, goal: string): Promise<TaskSummary> {
  return patch<TaskSummary>(`/tasks/${encodeURIComponent(taskId)}`, { goal })
}

/** 指派动作：在任务目标下新建一个用户指派的动作，先于规划者排出的动作被执行。 */
export async function assignTaskAction(taskId: string, instruction: string): Promise<{ id: string }> {
  return post<{ id: string }>(`/tasks/${encodeURIComponent(taskId)}/actions`, { instruction })
}

/** 否决动作：待执行或执行中的动作落「已否决」，执行中的立即中断，规划者不再重提等效动作。 */
export async function rejectTaskAction(taskId: string, actionId: string, reason: string): Promise<void> {
  await post(`/tasks/${encodeURIComponent(taskId)}/actions/${encodeURIComponent(actionId)}/reject`, { reason })
}
