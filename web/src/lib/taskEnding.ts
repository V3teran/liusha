// 任务结束原因 → 中文标签。与后端 task.Ending 同一词表：状态说明「停没停」，结束原因说明「为什么
// 停」——同是已完成，规划收敛与动作预算用尽是两种结局，界面要分得开。

import type { TaskEnding } from '@/api/types'

const ENDING_LABELS: Record<Exclude<TaskEnding, ''>, string> = {
  converged: '规划收尾',
  budget: '动作预算用尽',
  timeout: '运行超时',
  stopped: '手动停止',
  failed: '执行出错',
  retries: '中断次数达上限',
}

/** 结束原因的标签；进行中（空）返回空串，未知值原样返回。 */
export function endingLabel(ending: TaskEnding | string): string {
  if (!ending) return ''
  return ENDING_LABELS[ending as Exclude<TaskEnding, ''>] ?? ending
}
