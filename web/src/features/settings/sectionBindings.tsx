import { OverrideStatus } from '@/features/config/OverrideStatus'
import type { SettingSection } from './useSettingSection'
import { confirmAction } from '@/components/ui/confirm'

// SettingStatus 是设置字段的自定义状态条（未自定义时不渲染）。
export function SettingStatus<T>({ s, field }: { s: SettingSection<T>; field: keyof T & string }) {
  const d = s.detail
  if (!d) return null
  return (
    <OverrideStatus
      state={d.overrides[field]}
      current={d.values[field]}
      busy={s.resetting === field}
      onReset={async () => {
        const ok = await confirmAction({
          title: '恢复出厂',
          message: '把该项恢复为出厂值？你的修改会被清除。',
          confirmLabel: '恢复出厂',
        })
        if (ok) void s.resetField(field)
      }}
    />
  )
}

// sectionProps 是分区卡的通用属性（加载 / 保存 / 放弃 / 本组恢复出厂）。
export function sectionProps<T>(s: SettingSection<T>) {
  return {
    loading: s.loading,
    error: s.error,
    saving: s.saving,
    saved: s.saved,
    isDirty: s.isDirty,
    onSave: () => void s.onSave(),
    onDiscard: s.discard,
    customizedCount: s.detail ? Object.keys(s.detail.overrides).length : 0,
    resettingAll: s.resetting === 'all',
    onResetAll: async () => {
      const ok = await confirmAction({
        title: '本组恢复出厂',
        message: '把本组全部字段恢复为出厂值？其他分组不受影响。',
        confirmLabel: '本组恢复出厂',
      })
      if (ok) void s.resetField()
    },
  }
}
