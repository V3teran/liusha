import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { listAssistantModels, setAssistantModel } from '@/api/conversations'
import type { AssistantChoice, AssistantModel, AnswerModel, Conversation } from '@/api/types'
import { conversationKeys } from './useConversationQueries'

export const assistantModelsKey = ['conversations', 'assistant-models'] as const

/** 没给助手另选时的选择：跟随助手的模型池与那一行自己设的思考深度。 */
export const DEFAULT_ASSISTANT_CHOICE: AssistantChoice = { assistant_model: '', assistant_reasoning_effort: '' }

/** 会话上给助手存的选择；没存的键（跟随缺省）服务端不带，这里按「没另选」补齐。 */
export function assistantChoiceOf(conv: Pick<Conversation, 'assistant_model' | 'assistant_reasoning_effort'>): AssistantChoice {
  return {
    assistant_model: conv.assistant_model ?? '',
    assistant_reasoning_effort: conv.assistant_reasoning_effort ?? '',
  }
}

/** 这次给助手另选了什么（有没有和缺省不一样的地方）。 */
export function isDefaultChoice(choice: AssistantChoice): boolean {
  return choice.assistant_model === '' && choice.assistant_reasoning_effort === ''
}

/** 会话里可以给助手选的模型，与没人另选时谁来答。模型配置不常改，半分钟内不重复取。 */
export function useAssistantModels() {
  return useQuery({ queryKey: assistantModelsKey, queryFn: listAssistantModels, staleTime: 30_000 })
}

/**
 * 把给助手选的模型记到会话上。会话详情的缓存当场换成新的（输入框与顶栏读到的是刚选的），记不上退回
 * 原来的，记上了再按服务端的对一遍——与服务端校验后的写法一致。
 */
export function useSetAssistantModel() {
  const queryClient = useQueryClient()
  return useMutation<void, Error, { convId: string; choice: AssistantChoice }, { previous: Conversation | undefined }>({
    mutationFn: async ({ convId, choice }) => {
      await setAssistantModel(convId, choice)
    },
    onMutate: async ({ convId, choice }) => {
      const key = conversationKeys.detail(convId)
      await queryClient.cancelQueries({ queryKey: key })
      const previous = queryClient.getQueryData<Conversation>(key)
      queryClient.setQueryData<Conversation>(key, (conversation) => (conversation ? { ...conversation, ...choice } : conversation))
      return { previous }
    },
    onError: (_error, { convId }, context) => {
      if (context?.previous) queryClient.setQueryData(conversationKeys.detail(convId), context.previous)
    },
    onSettled: (_data, _error, { convId }) => {
      void queryClient.invalidateQueries({ queryKey: conversationKeys.detail(convId) })
    },
  })
}

/** 「跟随缺省」那一项的说法：写明不另选时是谁来答（同档有几个都列出）；助手没配时照实说。 */
export function defaultModelLabel(defaults: readonly AssistantModel[]): string {
  if (defaults.length === 0) return '跟随缺省（助手还没配模型）'
  return `跟随缺省（${defaults.map((m) => m.name).join(' / ')}）`
}

/** 一条回答用的模型在界面上叫什么：落回答时记下的显示名；没有就显示模型名。 */
export function answerModelName(answer: AnswerModel): string {
  return answer.name || answer.id
}
