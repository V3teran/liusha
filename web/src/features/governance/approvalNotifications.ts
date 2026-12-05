import { useEffect, useRef, useSyncExternalStore } from 'react'
import { usePendingApprovalCount } from './useGovernanceQueries'

// 审批的桌面通知：控制台标签页在后台时，有新的待处理审批就弹系统通知。默认关闭，由人在
// 「审批」页打开（浏览器要先授权）。待处理数靠轮询（没有全局推送），数量变多才通知。

const STORAGE_KEY = 'liusha.approval-notifications'
const listeners = new Set<() => void>()

function supported(): boolean {
  return typeof window !== 'undefined' && 'Notification' in window
}

function read(): boolean {
  return supported() && localStorage.getItem(STORAGE_KEY) === '1' && Notification.permission === 'granted'
}

function subscribe(fn: () => void) {
  listeners.add(fn)
  return () => listeners.delete(fn)
}

/** 桌面通知是否开着（浏览器已授权且人打开了它）。 */
export function useApprovalNotificationsEnabled(): { supported: boolean; enabled: boolean; set: (on: boolean) => Promise<boolean> } {
  const enabled = useSyncExternalStore(subscribe, read, () => false)
  const set = async (on: boolean) => {
    if (!supported()) return false
    if (on && Notification.permission !== 'granted') {
      const granted = (await Notification.requestPermission()) === 'granted'
      if (!granted) return false
    }
    localStorage.setItem(STORAGE_KEY, on ? '1' : '0')
    listeners.forEach((fn) => fn())
    return true
  }
  return { supported: supported(), enabled, set }
}

/** 挂在外壳上：待处理数变多、标签页在后台时弹一条系统通知。 */
export function useApprovalNotifications() {
  const { data: count } = usePendingApprovalCount()
  const { enabled } = useApprovalNotificationsEnabled()
  const last = useRef<number | undefined>(undefined)
  useEffect(() => {
    if (count === undefined) return
    const previous = last.current
    last.current = count
    if (!enabled || previous === undefined || count <= previous || !document.hidden) return
    const n = new Notification('有新的审批待处理', { body: `待处理 ${count} 项`, tag: 'liusha-approvals' })
    n.onclick = () => {
      window.focus()
      window.location.assign('/approvals')
    }
  }, [count, enabled])
}
