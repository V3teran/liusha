// 任务状态 → 中文标签 + 色。单一真相源：任务列表 / 任务详情 / 会话列表 / 概览 / 凭证 / 流量共用，
// 确保全站一套词（不以布尔 running 二元判定，aborted 不会被显示成"已完成"）。
//
// 状态来自任务层真实态：active / completed / aborted / 空=普通会话（没有关联任务）。
// active 有两种说法：知道暂停与否时说「运行中 / 已暂停」（暂停是 active 的子状态）；
// 只知道 status 时说「进行中」——它同时涵盖运行与暂停，没有把握就不说成在跑。
/** plain = 普通会话（没有关联任务，自身没有状态）。 */
export type TaskStatusKey = 'active' | 'paused' | 'completed' | 'aborted' | 'plain'

export interface TaskStatusMeta {
  label: string
  key: TaskStatusKey
  color: string
}

// 色引用设计 token（随主题、已按 WCAG AA 校准），返回 CSS 值字符串。
// paused 不传 = 不知道暂停与否。
export function taskStatusMeta(status: string | undefined, paused?: boolean): TaskStatusMeta {
  switch (status) {
    case 'active':
      if (paused) return { label: '已暂停', key: 'paused', color: 'var(--status-neutral)' }
      return { label: paused === false ? '运行中' : '进行中', key: 'active', color: 'var(--status-success)' }
    case 'completed':
      return { label: '已完成', key: 'completed', color: 'var(--status-info)' }
    case 'aborted':
      return { label: '已中止', key: 'aborted', color: 'var(--status-neutral)' }
    default:
      return { label: '普通会话', key: 'plain', color: 'var(--text-tertiary)' } // 没有关联任务
  }
}
