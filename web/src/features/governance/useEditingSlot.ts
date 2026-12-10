import { useCallback, useRef, useState } from 'react'
import { confirmDiscard } from '@/components/ui/confirm'

/**
 * 逐条管理的列表里同一时刻只开一个行内编辑器（'new' = 新建那一条）。编辑器经 setDirty 报告自己有没有
 * 没保存的改动；换去编辑别的、新建、取消时有改动就先确认丢弃——编辑器一换掉，它手里的草稿就没了。
 * 保存成功后用 finish 直接收起，不再问。
 */
export function useEditingSlot() {
  const [editing, setEditing] = useState<string | null>(null)
  const dirty = useRef(false)
  const setDirty = useCallback((d: boolean) => {
    dirty.current = d
  }, [])
  const switchTo = useCallback(async (next: string | null) => {
    if (dirty.current && !(await confirmDiscard())) return
    dirty.current = false
    setEditing(next)
  }, [])
  const finish = useCallback(() => {
    dirty.current = false
    setEditing(null)
  }, [])
  return { editing, switchTo, finish, setDirty }
}
