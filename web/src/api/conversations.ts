/**
 * 会话域 API 客户端（会话列表 / 消息回看 / 多轮续接）
 *
 * 复用 client.ts 的 fetch 封装（同源自动携带登录会话 Cookie）。
 * 特例语义（cookie、消息发送的 409）在各自函数上就地注明。
 */

import { del, get, patch, post, put } from './client'
import type { AssistantChoice, AssistantModelOptions, AttachmentRef, Conversation, Message } from './types'

/** 单个会话（标题、关联任务等）；不存在时抛 404。 */
export async function getConversation(convId: string): Promise<Conversation> {
  return get<Conversation>(`/conversations/${encodeURIComponent(convId)}`)
}

/**
 * 分页获取会话列表（offset 翻页——会话列表按 updated_at 排序，活跃会话会被顶到最前，
 * 没有稳定单调游标可用，故用 offset；这个数据量级下足够，翻页时小幅重排是可接受的权衡）。
 *
 * 来源与关键词都在服务端过滤（非前端在单页结果上再过滤）：分页边界必须建立在已过滤的集合上，
 * 否则其它页的会话搜不到，「共 N 个会话」与实际翻得到的条数也对不上。
 */
export interface ConversationQuery {
  limit?: number // 每页条数（后端默认 30）
  offset?: number // 跳过条数（默认 0 = 首页）
  source?: string // 下发来源（direct 人工下发 / proxy 代理捕获；普通会话归 direct）
  search?: string // 关键词：会话标题、所属任务的目标或会话 ID 前缀
}

export async function listConversations({
  limit = 30,
  offset = 0,
  source = '',
  search = '',
}: ConversationQuery = {}): Promise<{ conversations: Conversation[]; hasMore: boolean; total: number }> {
  const q = new URLSearchParams({ limit: String(limit), offset: String(offset) })
  if (source) q.set('source', source)
  if (search.trim()) q.set('search', search.trim())
  const res = await get<{ conversations: Conversation[]; has_more: boolean; total: number }>(`/conversations?${q}`)
  return { conversations: res.conversations, hasMore: res.has_more, total: res.total }
}

/**
 * 获取会话中的消息（自动分页拉全）。
 *
 * 后端单次返回上限 500 条（clampLimit），长会话（active 扫描动辄上千条事件）一次拉不完。
 * 故内部循环按 after_seq 翻页直到拉空——否则打开/刷新长会话只显示前 500 条，
 * 停在中途某条（实测停在 planner 收尾报告之前，用户看不到最终结果）。
 *
 * @param convId 会话 ID
 * @param afterSeq 起始游标，仅返回 Seq > afterSeq 的消息（默认 0 = 从头拉全）
 */
export async function listMessages(convId: string, afterSeq = 0): Promise<Message[]> {
  const PAGE = 500 // 与后端 maxListLimit 对齐：返回 < PAGE 即最后一页
  const all: Message[] = []
  let cursor = afterSeq
  for (;;) {
    const page = (await get<{ messages: Message[] }>(`/conversations/${convId}/messages?after_seq=${cursor}`)).messages
    if (page.length === 0) break
    all.push(...page)
    cursor = page[page.length - 1].seq
    if (page.length < PAGE) break
  }
  return all
}

/**
 * 从会话发起任务
 * @param brief 任务目标描述
 * @param scenario 消息被判为要执行时所建任务的场景 code（空串 = 无场景；不传 = 后端缺省渗透测试）
 * @param assistant 发出首条消息时给助手选的模型与思考深度：新会话随首条消息建立，这个选择只能跟着它来
 * @returns conversation_id 和 task_id（意图是提问、不下发 task 时 task_id 为空）
 */
export async function startConversation(
  brief: string,
  attachments: AttachmentRef[] = [],
  scenario?: string,
  askOnly?: boolean,
  assistant?: AssistantChoice,
): Promise<{ conversation_id: string; task_id: string }> {
  return post('/conversations', {
    brief,
    attachments: attachments.length > 0 ? attachments : undefined,
    scenario,
    ask_only: askOnly,
    ...(assistant ?? {}),
  })
}

/**
 * 记下这份会话给助手选的模型与思考深度（PUT /conversations/:id/assistant-model），返回记下的选择。
 * 落库即生效、不随某条消息走。选不了（模型不存在、已停用、没有密钥，或思考深度不在档位里）是 400。
 */
export function setAssistantModel(convId: string, choice: AssistantChoice): Promise<AssistantChoice> {
  return put<AssistantChoice>(`/conversations/${encodeURIComponent(convId)}/assistant-model`, choice)
}

/** 会话里可以给助手选的模型，与没人另选时谁来答。 */
export function listAssistantModels(): Promise<AssistantModelOptions> {
  return get<AssistantModelOptions>('/conversations/assistant-models')
}

/**
 * 多轮：往已有会话追加动作消息。落库即 200，意图分类与分流在服务端异步完成——
 * 扫描进行中/暂停中收到 action 指令的反馈由时间线提示消息给出（无同步 busy 判定）。
 * 点名是投递地址（任何用途下都可以带）：被点到的工作成员由服务层按消息的用途分派——要执行的
 * 走正式入口（点到执行者是指派、只点到监察者是复核、其余是补充要求），提问的由被点到的成员公开
 * 回应；助手只在自己被点到、或没有点到工作成员时回答。正文里手敲的「@显示名」服务端也认。
 * @param convId 会话 ID
 * @param content 消息内容
 * @param refs 引用的工作项（探索图节点编号）：只有绑定了任务的会话有可引用的东西，服务端按任务
 *   核对归属并取定标题；编号不存在或不属于这个任务是 400
 * @param mentions 输入框的提及芯片（成员代码；all = 所有人）
 * @returns intent
 */
export async function followUp(
  convId: string,
  content: string,
  attachments: AttachmentRef[] = [],
  scenario?: string, // 会话尚未绑定任务时，消息被判为要执行所建任务的场景（语义同 startConversation）
  askOnly?: boolean,
  refs: string[] = [],
  mentions: string[] = [],
): Promise<{ intent: string }> {
  return post(`/conversations/${convId}/messages`, {
    content,
    attachments: attachments.length > 0 ? attachments : undefined,
    scenario,
    ask_only: askOnly,
    refs: refs.length > 0 ? refs : undefined,
    mentions: mentions.length > 0 ? mentions : undefined,
  })
}

// 删除会话及其消息（后端 message FK CASCADE 连带删；不动关联 scan/finding 成果）。
// 失败抛 ApiError（带服务端给的原因）；关联任务仍在跑时是 409，调用方据状态码提示「先停后删」。
export async function deleteConversation(convId: string): Promise<void> {
  await del(`/conversations/${encodeURIComponent(convId)}`)
}

// 重命名会话标题（PATCH /conversations/:id）：标题不能为空白（后端回 400）；改过名的对话不再被自动生成的标题覆盖。
export async function renameConversation(convId: string, title: string): Promise<void> {
  await patch(`/conversations/${convId}`, { title })
}

// 公开讨论不走意图判定，也不经过任务操作入口：被点到的工作成员公开回应（只读的一轮，结论就是
// 它的回应），被点到的助手回答；回复一条还在等回应的求答是在作答。refs 是引用的工作项（探索图
// 节点编号），语义同 followUp。
export function postDiscussion(convId: string, content: string, mentions: string[], replyTo?: number, refs: string[] = []) {
  return post<Message>(`/conversations/${encodeURIComponent(convId)}/discussions`, {
    content, mentions, reply_to: replyTo, refs: refs.length > 0 ? refs : undefined,
  })
}

export function withdrawDiscussion(convId: string, seq: number) {
  return del<Message>(`/conversations/${encodeURIComponent(convId)}/discussions/${seq}`)
}
