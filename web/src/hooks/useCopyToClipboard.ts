import { useCallback, useEffect, useRef, useState } from 'react'
import { toast } from '@/components/ui/toast'
import { copyText } from '@/lib/clipboard'

const RESET_DELAY_MS = 1600

/**
 * 「点击复制 → 按钮短暂变 ✓ → 自动恢复」的通用状态机。
 * key 支持同一处存在多个复制按钮（如详情抽屉的多个 section），只有触发的那个 key 会短暂标记为已复制。
 * 卸载时清理挂起的 timeout，避免组件卸载后仍尝试 setState。
 *
 * 复制经 lib/clipboard：原生剪贴板只在 https 或本机地址上可用，内网用 http 部署时退回 execCommand——
 * 直接调原生接口的话，这类部署上每个复制按钮都点了没反应。两条路都不通时说一声，不让人以为已经复制了。
 */
export function useCopyToClipboard() {
  const [copiedKey, setCopiedKey] = useState('')
  const timerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)

  useEffect(() => () => clearTimeout(timerRef.current), [])

  const copy = useCallback(async (key: string, text: string) => {
    if (!(await copyText(text))) {
      toast.error('复制失败：浏览器不让写剪贴板，请手动选中复制')
      return
    }
    setCopiedKey(key)
    clearTimeout(timerRef.current)
    timerRef.current = setTimeout(() => setCopiedKey((k) => (k === key ? '' : k)), RESET_DELAY_MS)
  }, [])

  return { copiedKey, copy }
}
