import { describe, expect, it } from 'vitest'
import { endingLabel } from './taskEnding'

describe('endingLabel 任务结束原因', () => {
  it('进行中（空）返回空串', () => {
    expect(endingLabel('')).toBe('')
  })

  it('六种结局各有中文标签', () => {
    expect(endingLabel('converged')).toBe('规划收敛')
    expect(endingLabel('budget')).toBe('动作预算用尽')
    expect(endingLabel('timeout')).toBe('运行超时')
    expect(endingLabel('stopped')).toBe('手动停止')
    expect(endingLabel('failed')).toBe('执行出错')
    expect(endingLabel('retries')).toBe('中断次数达上限')
  })

  it('未知值原样返回（后端新词表先于前端到位时不丢信息）', () => {
    expect(endingLabel('new-ending')).toBe('new-ending')
  })
})
