import { useEffect, useRef, useSyncExternalStore } from 'react'
import { preference } from '@/lib/preference'
import { usePendingApprovalCount } from './useGovernanceQueries'

// 审批的桌面通知：控制台标签页在后台时，有新的待批准审批就弹系统通知。默认关闭，由人在
// 「审批」页打开（浏览器要先授权）。待批准数靠轮询（没有全局推送），数量变多才通知——所以
// 那条查询在后台也照常轮询（见 usePendingApprovalCount），否则人在后台时拿不到新数、通知不弹。

const notificationPreference = preference('liusha.approval-notifications')
const listeners = new Set<() => void>()

function supported(): boolean {
  return typeof window !== 'undefined' && 'Notification' in window
}

function read(): boolean {
  return supported() && notificationPreference.read() === '1' && Notification.permission === 'granted'
}

function subscribe(fn: () => void) {
  listeners.add(fn)
  return () => listeners.delete(fn)
}

/** 桌面通知是否开着（浏览器已授权且人打开了它）。 */
export function useApprovalNotificationSetting(): { supported: boolean; enabled: boolean; set: (on: boolean) => Promise<boolean> } {
  const enabled = useSyncExternalStore(subscribe, read, () => false)
  const set = async (on: boolean) => {
    if (!supported()) return false
    if (on && Notification.permission !== 'granted') {
      const granted = (await Notification.requestPermission()) === 'granted'
      if (!granted) return false
    }
    notificationPreference.write(on ? '1' : '0')
    listeners.forEach((fn) => fn())
    return true
  }
  return { supported: supported(), enabled, set }
}

/** 挂在外壳上：待批准数变多、标签页在后台时弹一条系统通知。 */
export function useApprovalNotifications() {
  const { data: count } = usePendingApprovalCount()
  const { enabled } = useApprovalNotificationSetting()
  const last = useRef<number | undefined>(undefined)
  useEffect(() => {
    if (count === undefined) return
    const previous = last.current
    last.current = count
    // 第一次拿到的数只记下基线，不通知：打开控制台时已经压着的审批不算「新来的」
    if (!enabled || previous === undefined || count <= previous || !document.hidden) return
    const n = new Notification('有新的审批待批准', { body: `待批准 ${count} 项`, tag: 'liusha-approvals' })
    n.onclick = () => {
      window.focus()
      window.location.assign('/approvals')
    }
  }, [count, enabled])
}
