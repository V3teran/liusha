import { describe, expect, it, vi, afterEach } from 'vitest'
import {
  adjustTaskGoal,
  assignTaskAction,
  controlTask,
  createTasks,
  getTaskDetail,
  getTaskEndings,
  getTaskRun,
  getTaskUsage,
  listTasks,
  rejectTaskAction,
} from './tasks'

const nativeFetch = globalThis.fetch
afterEach(() => {
  ;(globalThis as any).fetch = nativeFetch
  vi.clearAllMocks()
})

function mockJson(status: number, json: unknown) {
  return vi.fn().mockResolvedValue({
    ok: status >= 200 && status < 300,
    status,
    json: () => Promise.resolve(json),
  })
}

describe('任务域 API', () => {
  it('listTasks 的筛选与分页进查询串；空筛选只有路径', async () => {
    const fn = mockJson(200, { items: [], total: 0 })
    ;(globalThis as any).fetch = fn

    await listTasks()
    expect(fn).toHaveBeenCalledWith('/api/tasks')

    await listTasks(2, 50, { status: 'active', search: '扫描', source: 'direct' })
    const url = (fn.mock.calls[1] as unknown as string[])[0] as string
    expect(url).toContain('/api/tasks?')
    expect(url).toContain('status=active')
    expect(url).toContain(encodeURIComponent('扫描'))
    expect(url).toContain('source=direct')
    expect(url).toContain('page=2')
    expect(url).toContain('size=50')
  })

  it('getTaskEndings 解出 items；其余端点各就各位', async () => {
    const fn = mockJson(200, { items: [] })
    ;(globalThis as any).fetch = fn

    await getTaskEndings('t1')
    await getTaskDetail('t1')
    await getTaskUsage('t1')
    await getTaskRun('t1')
    const urls = fn.mock.calls.map((c) => c[0] as string)
    expect(urls).toContain('/api/tasks/t1/endings')
    expect(urls).toContain('/api/tasks/t1')
    expect(urls).toContain('/api/tasks/t1/usage')
    expect(urls).toContain('/api/tasks/t1/run')
  })

  it('createTasks POST 提交体（立即下发 cron 为空串）', async () => {
    const fn = mockJson(201, { assignment_id: 'a1' })
    ;(globalThis as any).fetch = fn

    await expect(
      createTasks({ title: '批次', briefs: ['目标一'], cron: '' }),
    ).resolves.toEqual({ assignment_id: 'a1' })
    expect(fn).toHaveBeenCalledWith('/api/tasks', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ title: '批次', briefs: ['目标一'], cron: '' }),
    })
  })

  it('定时下发：cron 非空原样提交', async () => {
    const fn = mockJson(200, { scheduled: true, schedule_id: 's1' })
    ;(globalThis as any).fetch = fn

    await createTasks({ title: '模板', briefs: ['目标'], cron: '* * * * *' })
    expect(fn).toHaveBeenCalledWith('/api/tasks', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ title: '模板', briefs: ['目标'], cron: '* * * * *' }),
    })
  })

  it('controlTask POST action', async () => {
    const fn = mockJson(200, {})
    ;(globalThis as any).fetch = fn

    await controlTask('t1', 'pause')
    expect(fn).toHaveBeenCalledWith('/api/tasks/t1/control', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ action: 'pause' }),
    })
  })

  it('adjustTaskGoal PATCH goal；指派 POST instruction', async () => {
    const fn = mockJson(200, {})
    ;(globalThis as any).fetch = fn

    await adjustTaskGoal('t1', '新目标')
    expect(fn).toHaveBeenCalledWith('/api/tasks/t1', {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ goal: '新目标' }),
    })

    await assignTaskAction('t1', '复核这条请求')
    expect(fn).toHaveBeenCalledWith('/api/tasks/t1/actions', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ instruction: '复核这条请求' }),
    })
  })

  it('否决动作 POST 理由（动作编号转义）', async () => {
    const fn = mockJson(200, {})
    ;(globalThis as any).fetch = fn

    await rejectTaskAction('t1', 'a/b', '与目标无关')
    expect(fn).toHaveBeenCalledWith('/api/tasks/t1/actions/a%2Fb/reject', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ reason: '与目标无关' }),
    })
  })
})
