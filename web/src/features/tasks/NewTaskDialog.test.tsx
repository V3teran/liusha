import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { NewTaskDialog } from './NewTaskDialog'
import { createTasks } from '@/api/tasks'
import { useToastStore } from '@/components/ui/toast'

vi.mock('@/api/tasks', () => ({ createTasks: vi.fn() }))
vi.mock('@/features/scenarios/ScenarioSelect', () => ({ ScenarioSelect: () => null }))

const mCreate = createTasks as unknown as ReturnType<typeof vi.fn>

function renderDialog(onOpenChange = vi.fn()) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={qc}>
      <NewTaskDialog open onOpenChange={onOpenChange} />
    </QueryClientProvider>,
  )
}

describe('NewTaskDialog', () => {
  beforeEach(() => {
    mCreate.mockReset()
    mCreate.mockResolvedValue({ scheduled: false, task_count: 1 })
  })

  it('打开时焦点落在第一个字段（名称）上，不在关闭按钮上', async () => {
    renderDialog()
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('textbox', { name: '名称' })))
  })

  it('立即下发不收描述：描述框不出现，提交体不带描述', async () => {
    const user = userEvent.setup()
    renderDialog()
    expect(screen.queryByLabelText('模板描述')).toBeNull()
    await user.type(screen.getByRole('textbox', { name: '任务目标' }), '扫描 http://a.test')
    await user.click(screen.getByRole('button', { name: '创建' }))
    await waitFor(() => expect(mCreate).toHaveBeenCalled())
    expect(mCreate.mock.calls[0][0]).not.toHaveProperty('description')
    expect(mCreate.mock.calls[0][0].cron).toBe('')
  })

  it('定时执行时才出现模板描述，并随模板提交', async () => {
    const user = userEvent.setup()
    mCreate.mockResolvedValue({ scheduled: true, schedule_id: 'sch-1', next_run_at: '2026-11-23T01:00:00Z' })
    renderDialog()
    await user.click(screen.getByRole('checkbox', { name: '定时执行' }))
    await user.type(screen.getByLabelText('模板描述'), '每周复扫')
    await user.type(screen.getByRole('textbox', { name: '任务目标' }), '扫描 http://a.test')
    await user.click(screen.getByRole('button', { name: '创建' }))
    await waitFor(() => expect(mCreate).toHaveBeenCalled())
    expect(mCreate.mock.calls[0][0]).toMatchObject({ description: '每周复扫', cron: '0 9 * * 1' })
  })

  // 成功即关弹层、结果走通知：曾停留 1.2 秒展示成功态，其间按钮与快捷键可再次提交原表单，
  // 重复创建批次或定时模板；关了又开，旧定时器还会把新表单关掉。
  it('创建成功立即关闭，结果用通知反馈', async () => {
    const user = userEvent.setup()
    const onOpenChange = vi.fn()
    renderDialog(onOpenChange)
    await user.type(screen.getByRole('textbox', { name: '任务目标' }), '扫描 http://a.test')
    await user.click(screen.getByRole('button', { name: '创建' }))
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false))
    expect(mCreate).toHaveBeenCalledTimes(1)
    expect(useToastStore.getState().items.some((t) => t.tone === 'success')).toBe(true)
  })
})
