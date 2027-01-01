import { useEffect } from 'react'
import { useBlocker } from 'react-router-dom'
import { confirmDiscard } from '@/components/ui/confirm'

/** 编辑器有未保存改动时，站内离页确认丢弃，刷新或关闭由浏览器提示。 */
export function useGuardDraft(dirty: boolean) {
  const blocker = useBlocker(({ currentLocation, nextLocation }) =>
    dirty && currentLocation.pathname !== nextLocation.pathname,
  )
  useEffect(() => {
    if (blocker.state !== 'blocked') return
    let active = true
    void confirmDiscard().then((discard) => {
      if (!active) return
      if (discard) blocker.proceed()
      else blocker.reset()
    })
    return () => { active = false }
  }, [blocker])

  useEffect(() => {
    if (!dirty) return
    const beforeUnload = (event: BeforeUnloadEvent) => {
      event.preventDefault()
      event.returnValue = true
    }
    window.addEventListener('beforeunload', beforeUnload)
    return () => window.removeEventListener('beforeunload', beforeUnload)
  }, [dirty])
}
