import { describe, expect, it } from 'vitest'
import { keyboardNodeId } from './nodeKeyboard'

// 探索图的节点可以用 Tab 聚焦，但按 Enter 只会让画布库在内部选中它，不触发点击——键盘用户
// 打不开节点详情（WCAG 2.1.1）。画布接住冒泡上来的 Enter / Space，按节点的 data-id 打开详情，
// 与鼠标点击走同一个入口。
function nodeElement(id: string) {
  const node = document.createElement('div')
  node.className = 'react-flow__node react-flow__node-exploration'
  node.dataset.id = id
  const inner = document.createElement('span')
  node.appendChild(inner)
  return { node, inner }
}

describe('keyboardNodeId', () => {
  it('焦点在节点上按 Enter 或 Space：返回这个节点的 id', () => {
    const { node } = nodeElement('n-1')
    expect(keyboardNodeId({ key: 'Enter', target: node })).toBe('n-1')
    expect(keyboardNodeId({ key: ' ', target: node })).toBe('n-1')
  })

  it('其他按键、或焦点不在节点上（缩放按钮、画布本身）：不打开任何节点', () => {
    const { node, inner } = nodeElement('n-1')
    expect(keyboardNodeId({ key: 'Tab', target: node })).toBeNull()
    expect(keyboardNodeId({ key: 'Enter', target: document.createElement('button') })).toBeNull()
    // 节点内部的元素不是节点本身：只认焦点落在节点外壳上（节点里没有别的可聚焦控件）
    expect(keyboardNodeId({ key: 'Enter', target: inner })).toBeNull()
    expect(keyboardNodeId({ key: 'Enter', target: null })).toBeNull()
  })

  it('按住不放的自动重复不再打开：每次打开写一条历史，重复会让后退停在同一个节点', () => {
    const { node } = nodeElement('n-1')
    expect(keyboardNodeId({ key: 'Enter', target: node, repeat: true })).toBeNull()
    expect(keyboardNodeId({ key: ' ', target: node, repeat: true })).toBeNull()
  })
})
