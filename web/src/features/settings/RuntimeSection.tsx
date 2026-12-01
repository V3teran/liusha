import { Field } from '@/features/config/ConfigDrawer'
import { NUMBER_INPUT_CLASS } from '@/components/ui/control'
import { SettingsSection } from './SettingsSection'
import { useSettingSection } from './useSettingSection'
import { SettingStatus, sectionProps } from './sectionBindings'

export function RuntimeSection() {
  const s = useSettingSection('runtime')
  const d = s.draft
  const invalid =
    !d ||
    d.step_tool_timeout_seconds <= 0 ||
    d.step_llm_timeout_seconds <= 0 ||
    d.tool_output_window_bytes <= 0 ||
    d.tool_output_window_bytes > 100000

  return (
    <SettingsSection
      title="工具运行时"
      saveDisabled={invalid}
      {...sectionProps(s)}
    >
      {d && (
        <>
          <Field label="工具超时钳制（秒）" aside={<SettingStatus s={s} field="step_tool_timeout_seconds" />}>
            <input
              type="number"
              min={1}
              className={NUMBER_INPUT_CLASS}
              value={d.step_tool_timeout_seconds}
              onChange={(e) => s.patch({ step_tool_timeout_seconds: Number(e.target.value) })}
            />
          </Field>
          <Field label="LLM 看门狗（秒）" aside={<SettingStatus s={s} field="step_llm_timeout_seconds" />}>
            <input
              type="number"
              min={1}
              className={NUMBER_INPUT_CLASS}
              value={d.step_llm_timeout_seconds}
              onChange={(e) => s.patch({ step_llm_timeout_seconds: Number(e.target.value) })}
            />
          </Field>
          <Field label="工具结果窗口（字节）" aside={<SettingStatus s={s} field="tool_output_window_bytes" />}>
            <input
              type="number"
              min={1}
              max={100000}
              className={NUMBER_INPUT_CLASS}
              value={d.tool_output_window_bytes}
              onChange={(e) => s.patch({ tool_output_window_bytes: Number(e.target.value) })}
            />
          </Field>
        </>
      )}
    </SettingsSection>
  )
}
