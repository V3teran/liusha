/**
 * 探索图节点的键盘打开：节点外壳可以用 Tab 聚焦，但画布库对 Enter / Space 只做内部选中、不触发点击，
 * 键盘用户打不开节点详情。画布接住冒泡上来的按键，焦点落在节点外壳上时返回它的 id，
 * 由调用方走与鼠标点击同一个入口打开详情。
 */

const NODE_CLASS = 'react-flow__node'

export function keyboardNodeId(e: { key: string; target: EventTarget | null; repeat?: boolean }): string | null {
  if (e.key !== 'Enter' && e.key !== ' ') return null
  // 按住不放的自动重复不算新的一次打开：每次打开写一条历史，重复会让后退停在同一个节点
  if (e.repeat) return null
  const el = e.target
  if (!(el instanceof HTMLElement) || !el.classList.contains(NODE_CLASS)) return null
  return el.dataset.id ?? null
}
