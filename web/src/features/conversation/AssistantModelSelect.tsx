import type { AssistantChoice, AnswerModel } from '@/api/types'
import { Select } from '@/components/ui/Select'
import { REASONING_EFFORT_OPTIONS } from '@/features/model/providerRules'
import { answerModelName, defaultModelLabel, useAssistantModels } from './useAssistantModels'
import { chipClass } from './cards/CardHeader'

interface AssistantModelSelectProps {
  value: AssistantChoice
  onChange: (choice: AssistantChoice) => void
  disabled?: boolean
  /** 正在把选择记到会话上：这期间两个下拉不可再改。 */
  saving?: boolean
}

/**
 * 给助手选模型与思考深度：输入框底部、场景选择器旁的两个下拉。模型只列已接入、用得了的行——接入与每个
 * 角色的缺省在模型页，这里不新建；「跟随缺省」那一项写明不另选时是谁来答。思考深度留空是用所选模型
 * 自己设的缺省。所选的模型已经用不了（停用、清掉密钥）时照它列出并写明，选它的人看得到要换。
 */
export function AssistantModelSelect({ value, onChange, disabled = false, saving = false }: AssistantModelSelectProps) {
  const { data } = useAssistantModels()
  if (!data) return null
  const unusable = value.assistant_model !== '' && !data.models.some((m) => m.code === value.assistant_model)
  if (data.models.length === 0 && !unusable) return null
  return (
    <>
      <Select
        size="sm"
        aria-label="助手的模型"
        title="这份会话里由哪个模型回答你问助手的话；模型页的模型池是对话没有另选时的缺省"
        className="max-w-[15rem] flex-shrink-0"
        value={value.assistant_model}
        disabled={disabled || saving}
        onChange={(e) => onChange({ ...value, assistant_model: e.target.value })}
      >
        <option value="">{defaultModelLabel(data.defaults)}</option>
        {unusable && <option value={value.assistant_model}>所选的模型（已不可用）</option>}
        {data.models.map((m) => (
          <option key={m.code} value={m.code}>{m.name}</option>
        ))}
      </Select>
      <Select
        size="sm"
        aria-label="助手的思考深度"
        title="推理模型回答前想多久；默认是用所选模型自己设的深度"
        className="max-w-[8.5rem] flex-shrink-0"
        value={value.assistant_reasoning_effort}
        disabled={disabled || saving}
        onChange={(e) => onChange({ ...value, assistant_reasoning_effort: e.target.value as AssistantChoice['assistant_reasoning_effort'] })}
      >
        <option value="">思考深度 · 默认</option>
        {REASONING_EFFORT_OPTIONS.map((o) => (
          <option key={o.value} value={o.value}>思考 · {o.label}</option>
        ))}
      </Select>
    </>
  )
}

/**
 * 助手一条回答的身份行上：这条回答用的是哪个模型。名字是落回答那一刻记下的（显示名；没有就显示
 * 模型名）——那一行之后被停用、改名或删掉，这条回答上的标签不变，所以不必现取模型清单。
 */
export function AnswerModelChip({ model }: { model: AnswerModel }) {
  return (
    <span className={chipClass} title="这条回答用的模型（模型配置里的哪一行）；同一份会话里换过模型时看得出哪条是谁答的">
      {answerModelName(model)}
    </span>
  )
}
