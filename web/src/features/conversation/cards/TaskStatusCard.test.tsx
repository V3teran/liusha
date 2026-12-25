import { describe, expect, it } from 'vitest'
import { render, screen } from '@testing-library/react'
import { TaskStatusCard } from './TaskStatusCard'
import type { TimelineEventMeta } from '@/api/types'

const md = (over: Partial<TimelineEventMeta>): TimelineEventMeta => ({
  kind: 'task_status',
  status: 'completed',
  rounds: 0,
  findings: 0,
  summary: '',
  reason: '',
  tool_name: '',
  call_id: '',
  args: '',
  result: '',
  duration_ms: 0,
  err: '',
  text: '',
  thinking: '',
  agent_name: '',
  in_tokens: 0,
  out_tokens: 0,
  latency_ms: 0,
  op: '',
  withdrawn: 0,
  action_id: '',
  approval_id: '',
  rule_code: '',
  severity: '',
  host: '',
  target: '',
  ...over,
})

describe('TaskStatusCard', () => {
  it('completed：标签 + 报告字段（推理轮数、发现数、结束原因），枚举不直出', () => {
    render(<TaskStatusCard md={md({ status: 'completed', rounds: 22, findings: 1, ending: 'converged' })} />)
    expect(screen.getByText('任务完成')).toBeTruthy()
    expect(screen.getByText(/22 轮/)).toBeTruthy()
    expect(screen.getByText(/1 个发现/)).toBeTruthy()
    expect(screen.getByText(/规划收敛/)).toBeTruthy()
    expect(screen.queryByText(/converged/)).toBeNull()
  })

  it('分别显示当次未结数、关闭异议和整体收尾异议，缺失不冒充零', () => {
    const { rerender } = render(<TaskStatusCard md={md({ ending: 'converged', outstanding: 0, disputed_count: 2, wrap_up_objection: '还有争议' })} />)
    expect(screen.getByText('无未结事项')).toBeVisible()
    expect(screen.getByText('2 项关闭有异议')).toBeVisible()
    expect(screen.getByText('监察者不同意收尾')).toBeVisible()
    rerender(<TaskStatusCard md={md({ ending: 'converged', disputed_count: 0, wrap_up_objection: '' })} />)
    expect(screen.getByText('无关闭异议')).toBeVisible()
    expect(screen.queryByText('无未结事项')).toBeNull()
    rerender(<TaskStatusCard md={md({ ending: 'converged' })} />)
    expect(screen.getByText('异议情况未记录')).toBeVisible()
    expect(screen.queryByText('无关闭异议')).toBeNull()
  })

  it('已知没有事项异议也不代表复核过整个收尾，数量非法不展示为零', () => {
    render(<TaskStatusCard md={md({ ending: 'converged', disputed_count: 0, outstanding: -1 })} />)
    expect(screen.getByText('无关闭异议')).toBeVisible()
    expect(screen.getByText('收尾意见未记录')).toBeVisible()
    expect(screen.getByText('未结事项未记录')).toBeVisible()
    expect(screen.queryByText('无未结事项')).toBeNull()
  })

  it('动作预算用尽的完成写明原因：做完了与被迫停下读得出区别', () => {
    render(<TaskStatusCard md={md({ status: 'completed', ending: 'budget' })} />)
    expect(screen.getByText(/动作预算用尽/)).toBeTruthy()
  })

  it('运行超时的终止写明「运行超时」，不像是被谁停掉的', () => {
    render(<TaskStatusCard md={md({ status: 'aborted', ending: 'timeout' })} />)
    expect(screen.getByText('任务已中止')).toBeTruthy()
    expect(screen.getByText(/运行超时/)).toBeTruthy()
  })

  it('人停止的终止不另写原因（标签本身已说明）；中断次数达上限由原因说明承担', () => {
    const { rerender } = render(<TaskStatusCard md={md({ status: 'aborted', ending: 'stopped' })} />)
    expect(screen.getByText('任务已停止')).toBeVisible()
    expect(screen.queryByText('手动停止')).toBeNull()
    expect(screen.getByText('异议情况未记录')).toBeVisible()
    rerender(<TaskStatusCard md={md({ status: 'aborted', ending: 'retries', reason: 'runner 连续中断 4 次' })} />)
    expect(screen.getByText(/runner 连续中断 4 次/)).toBeTruthy()
    expect(screen.queryByText(/retries/)).toBeNull()
  })

  it('dispatched：仅标签，无报告字段行', () => {
    render(<TaskStatusCard md={md({ status: 'dispatched' })} />)
    expect(screen.getByText('任务已下发')).toBeTruthy()
    expect(screen.queryByText(/轮/)).toBeNull()
  })

  it('aborted：携带原因', () => {
    render(<TaskStatusCard md={md({ status: 'aborted', ending: 'retries', reason: '连续中断' })} />)
    expect(screen.getByText('任务已中止')).toBeTruthy()
    expect(screen.getByText(/连续中断/)).toBeTruthy()
  })

  it('failed：携带错误原因', () => {
    render(<TaskStatusCard md={md({ status: 'failed', reason: 'sandbox unavailable' })} />)
    expect(screen.getByText('任务执行失败')).toBeTruthy()
    expect(screen.getByText(/sandbox unavailable/)).toBeTruthy()
  })

  it('findings=0 时不显示「0 个发现」（无坐实主张不展示空字段）', () => {
    render(<TaskStatusCard md={md({ status: 'completed', rounds: 3, findings: 0 })} />)
    expect(screen.queryByText(/0 个发现/)).toBeNull()
  })

  it('不认识的结束原因原样显示（宁多一字不瞒一况）', () => {
    render(<TaskStatusCard md={md({ status: 'aborted', ending: 'something_new' })} />)
    expect(screen.getByText(/something_new/)).toBeTruthy()
  })

  // 下发与开始是两件事：时间线上各有各的节点，开始由 runner 在首轮真正执行时落下
  it('started 与 dispatched 各是各的节点', () => {
    const { container } = render(<TaskStatusCard md={md({ status: 'started' })} />)
    expect(screen.getByText('任务已开始')).toBeTruthy()
    expect(container.querySelector('[data-card="task-status"]')).toBeTruthy()
    expect(screen.queryByText('任务已下发')).toBeNull()
  })
})
