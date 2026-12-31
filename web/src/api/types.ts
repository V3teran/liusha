import type { Source } from '@/lib/source'

export type MessageKind = 'message' | 'event'
export type MessageRole = 'user' | 'assistant'
// 自动识别的结论（后端 intent.Kind 镜像）：判不出来时是 undetermined——这条消息既没有执行也没有回答
export type MessageIntent = 'action' | 'ask' | 'undetermined'

/**
 * SSE 事件的元数据（agent 过程事件）
 * 小写 snake_case 键（后端手工 map 序列化，JSON 惯例）
 */
// TimelineEventMeta 是会话时间线事件消息（kind=event）的 metadata 载荷：
// 按 kind 分族消费（reasoning/step/tool_call/tool_result/task_status/finding/steering/announcement/notice/
// discussion），各卡片只读自己族的字段。
export interface TimelineEventMeta {
  kind: 'reasoning' | 'step' | 'tool_call' | 'tool_result' | 'task_status' | 'finding' | 'steering' | string
  status: string // task_status：任务生命周期状态（dispatched/completed/aborted/failed/paused/resumed）
  rounds: number // task_status/completed：推理轮数（与卡片「第 N 轮」同口径：一个智能体的一次运行=一轮）
  findings: number // task_status/completed：坐实发现数（晋升 result 的主张，中性领域词）
  ending?: string // task_status/completed|aborted：任务的结束原因（与任务的 ending 同一组取值：converged/budget/timeout/stopped/failed/retries）
  task_id?: string
  ending_id?: string // 这一次结束的记录，不随续接改变
  outstanding?: number
  disputed_count?: number // 有异议的关闭数量，未记录不等于零
  wrap_up_objection?: string // 仅收敛时适用，空串表示没有保留异议
  output_check?: 'passed' | 'failed' // 本轮输出约定的检查，不是正式结果
  suspended?: boolean
  reason: string // task_status/aborted|failed：原因
  call_id: string // tool_call/tool_result：同一次工具调用的关联 ID（并发同名工具乱序完成时按它精确配对）
  tool_name: string // tool_call/tool_result：工具名
  args: string // tool_call：入参 JSON 原文
  result: string // tool_result：输出预览（超长截断）
  duration_ms: number // tool_result：工具执行耗时(ms)
  err: string // tool_result：错误信息（空=成功）
  summary: string // finding：坐实发现的标题
  attachments?: AttachmentRef[] // user 消息：随消息提交的附件（芯片渲染 + 下载）
  severity: string // finding：分级（critical/high/medium/low/info——info 档为非漏洞信息成果）
  host: string // finding：目标主机
  target: string // finding：目标定位（URL/路径等）
  text: string // reasoning 的推理文字（已知协议在后端解析边界转人读叙述；原文在 模型调用页按调用可查）
  thinking: string // reasoning/step：这一轮最后一步 / 这一步的模型扩展思考（折叠区展示）
  agent_name: string // 产出该事件的 agent 名（planner/executor/evaluator/monitor；助手为 assistant）
  round_id?: string // reasoning/step/tool_call/tool_result：所属的轮（一次 agent 运行）的标识，同一轮的终稿、步与工具事件相同；标识上线之前的事件没有
  step_id?: string // step/tool_call/tool_result：所属的一步（模型想一步、为此调工具）的标识，一步的思考与它调起的工具相同；循环之外执行的调用与标识上线之前的事件没有
  in_tokens: number // reasoning：本轮 LLM 输入 token 累计
  out_tokens: number // reasoning：本轮 LLM 输出 token 累计
  latency_ms: number // reasoning：本轮墙钟耗时(ms)
  op: string // steering：引导操作（goal_adjusted/goal_appended/action_assigned/action_rejected/review_requested/approval_approved/approval_rejected/constraints_updated），正文是实际写入的内容
  refs?: WorkItemRef[] // user 消息 / discussion：引用的工作项（探索图节点与引用那一刻的标题），点开到图上的那个节点
  subject?: RoundSubject // reasoning：这一轮结论归属的工作项（执行者的动作、评估者验证的假设）；对着整张图的轮（规划、巡查）没有
  withdrawn?: number | boolean // steering 为撤回动作数，discussion 为撤回状态
  actor?: string
  mentions?: string[] // user 消息：点名（成员代码，all = 所有人）；问助手且没点名的只有 assistant；discussion / speech：点名；reasoning：回应里点到的
  ask_only?: boolean // user 消息：这条的用途是问助手——不是指令，即使点到了工作成员
  intent?: MessageIntent // user 消息：自动识别的结论（判出来之前消息已经在时间线上，结论到了更新同一条消息）
  reply_to?: number // discussion / assistant / reasoning：回应的那条消息的序号（公开讨论的回复、被点名之后工作成员的回应轮、助手在讨论里的回答）
  model?: AnswerModel // assistant 消息：这次回答用的模型（模型配置里的哪一行与模型名）——同一个会话里换过模型时，看得出哪条回答是谁答的；只有会话详情带
  target_seq?: number
  version?: number
  ask?: AskState // discussion 且 role=assistant：工作成员的一条求答，正等着群里的回应；状态会更新同一条消息
  message_seq?: number // steering/goal_appended、action_assigned、review_requested：这几步来自群里的哪条消息（时间线上回到它的入口）
  action_id: string // steering/action_*：被指派或否决的动作
  approval_id: string // approval：审批 ID（状态按它现取）；steering/approval_*：被决定的审批
  rule_code: string // approval / steering/approval_*：引用的审批规则编号
  veto_action?: boolean // steering/approval_rejected：人驳回时连动作一起否决了
}

// 一条求答的处境（后端 conversation.Speech 镜像）：waiting 还在等回应；closed 已结束，怎么结束的写在 outcome
// （answered 有人回应 / unanswered 等到时限没人回应 / abandoned 求答的一方没等到就中断了）。
export interface AskState {
  state: 'waiting' | 'closed'
  outcome?: 'answered' | 'unanswered' | 'abandoned'
  closed_at?: string
}

// 消息引用的工作项（后端 framework/workgroup.Ref 镜像）：探索图上的一个节点与引用那一刻的主文本。
// 正文仍然自包含，引用是为了追溯与阅读。
export interface WorkItemRef {
  node_id: string
  kind: string // objective / action / observation / result
  title: string
}

// 一轮结论归属的工作项：执行者的一轮属于它在做的动作，评估者的一轮属于它在验证的假设。
export interface RoundSubject {
  kind: string // action / hypothesis
  id: string
  title?: string
}

/**
 * 附件引用（后端 internal/attachment.Ref 镜像）：path 是工作区相对斜杠路径，
 * 下载走 /api/workspaces/raw，agent 侧路径由后端按挂载点拼装。
 */
export interface AttachmentRef {
  name: string
  size: number
  path: string
}

/**
 * SSE 消息帧
 * 字段名与后端 json tag 一致（snake_case，见 httpapi 各响应构造点）
 */
export interface Message {
  seq: number // 主键：会话内稳定顺序键
  conversation_id: string
  role: MessageRole
  kind: MessageKind
  content: string
  metadata: TimelineEventMeta | null
  created_at: string
}

/**
 * 会话
 * 字段名与后端 json tag 一致（snake_case，见 httpapi 各响应构造点）
 */
export interface Conversation {
  id: string
  title: string
  task_id: string // 关联 task.id（普通会话为空）——会话菜单据此跳转任务详情
  run_status?: string // 派生的真实运行态（active/completed/aborted；普通会话无此键）——列表显示用此
  run_paused?: boolean // active 的暂停子态——侧栏呼吸点据此停闪（暂停不在烧 token）
  finding_count?: number // 本会话关联 task 已挖到的发现数——会话列表行尾的发现数徽标
  pending_approvals?: number // 关联任务等人处理的审批数——会话列表行的「待批准 N」
  source?: string // 派生的下发来源（direct 人工下发 / proxy 代理捕获；普通会话归 direct）——双 tab 分流
  scenario?: string | null // 这份会话选定的场景 code（'' = 明确选了无场景）：助手按它带着场景背景，从这里建的任务也用它；null / 缺 = 从没选过，跟随缺省场景。绑定任务后以任务建时的快照为准，不再变。只有会话详情带
  // 给助手另选的模型与思考深度（见 AssistantChoice；缺或空 = 跟随缺省）。只管助手的回答；模型页的模型池是
  // 所有会话的缺省，这里是这一份会话的事。只有会话详情带
  assistant_model?: string // 模型配置里的一行（provider code）
  assistant_reasoning_effort?: ReasoningEffort | ''
  created_at: string
  updated_at: string
}

// 给助手做的一个选择：与 PUT /conversations/:id/assistant-model 的请求体、发起会话时随首条消息带的字段同名。
export interface AssistantChoice {
  assistant_model: string // '' = 跟随助手的模型池
  assistant_reasoning_effort: ReasoningEffort | '' // '' = 用那一行自己设的缺省深度
}

// 会话里可以给助手选的一个模型：模型配置里的一行。
export interface AssistantModel {
  code: string
  name: string // 显示名（模型页上那一行的名字）
  model: string // 模型名
  reasoning_effort: ReasoningEffort | '' // 那一行自己设的缺省思考深度；'' = 按模型默认
}

// 对话输入框里「助手的模型」那个选择器的事实（GET /conversations/assistant-models）。
export interface AssistantModelOptions {
  models: AssistantModel[] // 能选的：启用的、有密钥的行
  defaults: AssistantModel[] // 没人另选时接活的成员：助手模型池里顺位最小的那一档（同档之间按负载分担，可能是几个）
}

// 助手一条回答用的模型，落回答的那一刻取定。
export interface AnswerModel {
  code: string // 模型配置里的哪一行
  id: string // 模型名
  name?: string // 那一行当时的显示名；取不到时界面显示模型名
}

/**
 * 任务的用量合计（GET /tasks/:id/usage）。权威口径：后端 SUM llm_invocation + tool_invocation
 * （覆盖纯 tool_call 调用 + 缓存 token），非前端按 SSE 事件求和。状态与暂停见 TaskSummary。
 */
// RoleUsage 是某一个调用方名下的用量：四个智能体，或历史压缩等不在认知循环里的调用方。
export interface RoleUsage {
  role: string
  tokens: { in: number; out: number; cached: number }
  llm_calls: number
  llm_latency_ms: number
  tool_calls: number
  tool_duration_ms: number
}

export interface TaskUsage {
  tokens: { in: number; out: number; cached: number }
  llm_calls: number
  llm_latency_ms: number // 各 LLM 调用耗时之和
  tool_calls: number
  tool_duration_ms: number // 各工具执行耗时之和
  elapsed_ms: number // 墙钟：发起→结束（进行中到此刻），扣除续接前的停顿；动作与验证并行时小于上面两者之和
  by_role: RoleUsage[] // 同一批调用按调用方分开；各项之和等于上面的合计
}

// TaskRun 是任务当前存活的一轮 run（GET /tasks/:id/run）。process 是跑它的进程的日志名，即日志
// 文件名去掉 .log（runner、runner-2、serve）；还没被领取（pending）时为空。
export interface TaskRun {
  id: string
  status: string // pending | running
  process: string
  created_at: string
  heartbeat_at: string | null
}

/* ============================================================
   配置管理（agent 资源 CRUD）
   小写键（Go gin.H DTO：agentJson 单点序列化）。
   ============================================================ */

// ── 出厂默认 + 用户自定义 ─────────────────────────────────────────────
// 产品定义的内容（agent、内置技能、系统设置）出厂值随程序发布，用户只能逐字段自定义：
//   - 整值字段（文本/数值/枚举/布尔）记录用户的值与基线（修改时依据的出厂值）；
//   - 名单字段记录相对出厂的新增与删除，提交时以 SetChange（勾选 on / 取消 off）表达意图。

// FieldOverride 是一个已自定义字段的状态（后端 override.State）。
export interface FieldOverride {
  kind: 'replace' | 'set'
  default: unknown // 当前出厂值
  // replace：
  baseline: unknown | null // 修改时依据的出厂值；null = 升级前的修改，基线未知
  default_changed: boolean // 基线已知且与当前出厂值不同（出厂已更新）
  matches_default: boolean // 用户的值恰与当前出厂值相同
  // set：
  added?: unknown[]
  removed?: unknown[]
  stale?: unknown[] // 新增项里已不存在的（已下线）
}

export type Overrides = Record<string, FieldOverride>

// SetChange 是名单字段的一次提交：勾选与取消（可含 "*" = 全部，含以后新增）。
// 以操作而非最终清单提交，才能区分「全部中取消几项」与「只要这几项」。
export interface SetChange<T = string> {
  on: T[]
  off: T[]
}

// Agent 是智能体的生效配置（出厂值叠加用户自定义）。角色以 code 寻址，固定四个。
//   - charter       ：章程（角色定位、原则、策略；程序解析依赖的输出契约不在其中，不可改）
//   - function_tools：内置函数工具白名单；cli_tools：沙箱 CLI 工具白名单；skills：技能白名单
//     （三者中 "*" = 全部，含以后新增）
export interface Agent {
  code: string
  name: string
  charter: string
  description: string
  function_tools: string[]
  cli_tools: string[]
  skills: string[]
  max_iterations: number
}

// AgentConfig 是可自定义的字段（出厂值 defaults 与之同形）。
export type AgentConfig = Omit<Agent, 'code' | 'name'>

// AgentListItem 是列表项：生效配置 + 已自定义字段名。
export interface AgentListItem extends Agent {
  customized: string[]
}

export interface AgentDetail {
  agent: Agent
  defaults: AgentConfig
  overrides: Overrides
  contract: string // 输出契约原文（只读；随程序版本）
}

// Skill 是技能：内置（出厂种子，没改过的随版本更新）或自建；同 code 只有一个，自建占用时内置被遮蔽。
export interface Skill {
  code: string
  category: string
  name: string
  description: string
  body: string
  enabled: boolean
  is_builtin: boolean
}

// SkillContent 是技能可修改的字段（内置技能的出厂内容与之同形）。
export type SkillContent = Pick<Skill, 'name' | 'description' | 'body' | 'enabled'>

export interface SkillListItem extends Skill {
  customized: string[]
  shadows_builtin: boolean // 自建技能与某内置技能的标识符相同，内置版本被遮蔽
}

// Scenario 是任务所处情境的说明：建任务时快照到任务行，整份拼在各智能体系统提示词末尾。
export interface Scenario {
  code: string
  name: string
  description: string
  body: string
  enabled: boolean
  is_builtin: boolean
  is_default: boolean // 缺省场景（渗透测试）：常驻启用，不可停用
}

export type ScenarioContent = Pick<Scenario, 'name' | 'description' | 'body' | 'enabled'>

export interface ScenarioListItem extends Scenario {
  customized: string[]
  shadows_builtin: boolean // 自建场景与某内置场景的标识符相同，内置版本被遮蔽
}

export interface ScenarioDetail {
  scenario: Scenario
  defaults: ScenarioContent | null // 内置场景的出厂内容；自建场景为 null
  overrides: Overrides
  shadows_builtin: boolean
}

// SkillAgent 是技能详情里的一个智能体条目：involved 由后端按生效名单计算（含 "*" = 全部）。
export interface SkillAgent {
  code: string
  name: string
  involved: boolean
}

export interface SkillDetail {
  skill: Skill
  defaults: SkillContent | null // 内置技能的出厂内容；自建技能为 null
  overrides: Overrides
  shadows_builtin: boolean
  agents: SkillAgent[]
}

// 工具种类：function（进程内函数工具）/ cli（外置 CLI 工具白名单项）。
export type ToolKind = 'function' | 'cli'

// ToolAvailability 是工具的可用性：可用、沙盒没装（或没有浏览器）、没接入搜索服务。
export type ToolAvailability = 'available' | 'not_installed' | 'not_connected'

// Tool 是工具目录一项（GET /tools 列表、智能体页 function_tools/cli_tools 多选器候选）。
// 源出代码（函数注册表 + tools.yaml），DB 为启动期同步的只读目录。
export interface Tool {
  name: string
  kind: ToolKind
  category: string
  category_name: string // 分类显示名（后端目录同步写入：cli 取 tools.yaml，function 取 registry）
  description: string
  sort_order: number
  synced_at?: string
  // 此刻能不能用：CLI 工具看沙盒的 PATH，browser_drive 看沙盒的浏览器能力，web_search 看有没有接入
  // 搜索服务，其余函数工具恒可用。null = 判定依赖（沙盒、搜索服务配置）读不到、状态未知。
  // 工具实际可用 = 已装配到智能体 ∩ 可用。
  availability: ToolAvailability | null
}

// ToolListResponse 是 GET /tools 的响应信封（分页时带 total）。
export interface ToolListResponse {
  tools: Tool[]
  total: number
}

// ToolAgent 是工具详情里的一个智能体条目：轻量标识 + 是否已装配该工具（involved）。
// involved 由后端权威计算（按工具 kind 判 function_tools/cli_tools 是否含该工具名）。
export interface ToolAgent {
  code: string
  name: string
  involved: boolean
}

// ToolDetail 是 GET /tools/:name 的响应：工具全字段 + 全量智能体及各自装配态。
export interface ToolDetail {
  tool: Tool
  agents: ToolAgent[]
}

/* ============================================================
   模型配置（GET/POST/PUT/DELETE /models）
   两资源对应后端 llm_provider / llm_pool_member（事实源在 DB）。
   解析链：调用者角色 → 有序成员表（顺位 1 优先，同顺位并行分担，前一顺位整体不可用才降级）。
   小写键（Go gin.H DTO：providerJson/roleRouteJson 单点序列化）。
   安全铁律：密钥值前端仅在保存时明文提交一次（走 HTTPS），后端 AES-256-GCM 加密落库，
   任何 GET 响应都不回传密钥值；key_present 仅提示该 provider 是否已有可用密钥来源。
   ============================================================ */

// provider 协议类型：厂商 + 接口名——同一家有多种协议时只写厂商分不清。只认协议、不认服务：
// 官方、各家兼容端点、中转网关都按所用协议接入。
export type ProviderType = 'openai_chat_completions' | 'openai_responses' | 'anthropic_messages'

// 鉴权方式：密钥的携带方式，与协议正交（同一协议的不同服务可能只认其一），由测试连接识别。
export type AuthScheme = 'bearer' | 'x-api-key'

// 输出上限字段：协议声明单次输出上限所用的请求字段。OpenAI Chat Completions 下多数服务认 max_tokens，
// 部分推理模型只认 max_completion_tokens——由测试连接实测后记录；其余协议只有一个字段（Anthropic
// Messages 的 max_tokens、OpenAI Responses 的 max_output_tokens），随协议落定。
export type OutputLimitParam = 'max_tokens' | 'max_completion_tokens' | 'max_output_tokens'

// 思考深度（推理模型投入多少推理），由低到高四档。各协议按自己的字段下发，取值是各家的通行叫法；
// 「最高」在个别模型上叫 xhigh，由适配器映射。
export type ReasoningEffort = 'low' | 'medium' | 'high' | 'max'

// ProviderConfig 是一个 LLM provider（连接参数 + 能力标志）。
// code 是稳定引用键（角色路由 FK 指向它），创建后不可改；后端 JSON 字段即 code。
export interface ProviderConfig {
  code: string
  type: ProviderType | '' // 新建草稿未选协议时为空串；落库与响应恒为合法协议
  base_url: string
  default_model: string
  api_key?: string // 仅保存时携带的明文输入；编辑态留空 = 不修改已存密钥。GET 响应不含此字段。
  display_name: string // 显示名称：界面上唯一可读的标识（code 是 UUID）；必填、不区分大小写唯一，可随时改
  key_present: boolean // 是否已设置密钥（加密落库）
  key_last4?: string // 已存密钥末 4 位（脱敏辨识用，非机密）；未设置密钥时为空
  auth_scheme: AuthScheme // 鉴权方式（测试连接识别后回填）
  output_limit_param: OutputLimitParam // 输出上限字段（OpenAI Chat Completions 由测试连接识别后回填；其余协议随协议落定）
  // 数字字段是编辑期草稿：键入中可短暂为 ''（数字框清空态），保存被
  // providerInvalid 拦截，落库/网络载荷永远是 number。
  max_tokens: number | ''
  // 思考深度：推理模型投入多少推理；'' = 没设置（不下发这个参数，按模型自己的默认）
  reasoning_effort: ReasoningEffort | ''
  supports_tools: boolean
  supports_vision: boolean
  context_window: number | '' // model 总上下文窗口 tokens（react 历史压缩按此算阈值）
  concurrency: number | '' // 该行所在账号的同时在途请求上限（0 = 不限）；编辑期允许空串草稿
  description: string
  sort_order: number
  enabled: boolean
  created_at?: string
  updated_at?: string
}

// 调用者角色：模型池的路由键，与后端 framework/llm 的 CallRole 同一套词
// （审计里的 llm_invocation.role 也是它）。缺省池 default 用于「角色没配自己的池」。
export const CALL_ROLES = [
  'planner',
  'executor',
  'evaluator',
  'monitor',
  'compaction',
  'distill',
  'assistant',
] as const

export const ROLE_DEFAULT = 'default'

// 账号同时在途上限的缺省（与后端 llmconfig.DefaultConcurrency、库列缺省同值）：实测同一账号
// 在途 4 个以内时限流接近零，5 个起陡增。0 表示不限（显式填 0 才算）。
export const DEFAULT_CONCURRENCY = 4

// PoolMemberConfig 是模型池里的一名成员：顺位是同一角色内的次序（小的先用）。
export interface PoolMemberConfig {
  provider_code: string
  tier: number
}

// ModelPool 是一个角色的模型池（GET /models/pools 的一项）。
export interface ModelPool {
  role: string
  members: PoolMemberConfig[]
}

export interface PoolsResponse {
  pools: ModelPool[]
}

/* ============================================================
   provider 实测（不落库），两个操作各管一件事：
     测试连接 POST /models/providers/diagnose：以默认模型发对话请求，协商请求画像；
     拉取模型列表 POST /models/providers/models：只取可选模型，供选择默认模型。
   密钥来源：api_key 明文优先（新建/更换密钥）；留空则据 code 用后端已存密钥。
   ============================================================ */

// ProviderProbeTarget 是两个实测操作共有的目标（表单当前值）。
export interface ProviderProbeTarget {
  code?: string // 已存 provider code；api_key 留空时后端据此取已存密钥
  type: ProviderType
  base_url: string
  api_key?: string // 前端直填明文（优先于已存密钥）
  auth_scheme?: AuthScheme // 当前记录值，协商时优先尝试
}

// ProviderDiagnoseRequest 是测试连接的请求体：可用性只能由对话请求证明，模型必填。
export interface ProviderDiagnoseRequest extends ProviderProbeTarget {
  default_model: string
  output_limit_param?: OutputLimitParam
  reasoning_effort?: ReasoningEffort | '' // 按表单当前值实测：不支持的档位在这里就会暴露
}

// 测试连接的检查项与状态。后端按依赖顺序返回（端点 → 鉴权 → 模型 → 工具调用），前端按返回顺序渲染；
// 检索模型的实测复用同一套状态（向量、重排两项）。
export type DiagnosisStepKey = 'endpoint' | 'auth' | 'model' | 'tools' | 'embedding' | 'rerank'
export type DiagnosisStepStatus = 'ok' | 'fail' | 'warn' | 'skip'

export interface DiagnosisStep {
  key: DiagnosisStepKey
  status: DiagnosisStepStatus
  detail: string
  request?: string // 实际请求，如 "POST https://…/chat/completions"
  latency_ms?: number
}

// RetrievalModelConfig 是检索模型的生效配置（单行；地址与模型名留空 = 出厂默认，
// 响应里已折算为默认值；向量与重排共用一把密钥）。
export interface RetrievalModelConfig {
  base_url: string
  embedding_model: string
  rerank_model: string
  key_present: boolean
  key_last4: string
  updated_at: string | null // 从未保存过为 null
}

// RetrievalModelDraft 是检索模型的保存/实测入参：空字段 = 出厂默认；
// api_key 仅在更换密钥或首次配置时携带（留空 = 沿用已存密钥）。
export interface RetrievalModelDraft {
  base_url: string
  embedding_model: string
  rerank_model: string
  api_key?: string
}

// RetrievalDiagnosis 是检索模型的一次实测结果：向量与重排各一步。
export interface RetrievalDiagnosis {
  ok: boolean
  steps: DiagnosisStep[]
}

// DiagnosisProfile 是测试连接得到的请求画像（回填表单，保存后运行期按此发请求）。
export interface DiagnosisProfile {
  auth_scheme: AuthScheme
  output_limit_param: OutputLimitParam
  supports_tools?: boolean // 未测出结论时缺省
}

// DiagnosisSuggestion 是「换个写法能通」的建议（与表单当前值不同的协议或 Base URL）。
export interface DiagnosisSuggestion {
  type: ProviderType
  base_url: string
  auth_scheme: AuthScheme // 按建议写法实测通过的鉴权方式，采纳时一并回填
  reason: string
}

// Diagnosis 是一次测试连接的完整结果。
export interface Diagnosis {
  ok: boolean // 对话请求成功（配置可用）
  steps: DiagnosisStep[]
  profile: DiagnosisProfile | null // 打通后的请求画像；未打通为 null
  suggestion?: DiagnosisSuggestion
  base_url: string // 归一后的 Base URL
}

// ProviderModelList 是一次拉取模型列表的结果。status：ok 取到了列表；warn 端点不提供列表或
// 返回空列表（可直接填写模型名，不是错误）；fail 拉取失败（鉴权被拒、限流、网络等）。
export interface ProviderModelList {
  models: string[]
  status: Exclude<DiagnosisStepStatus, 'skip'>
  detail?: string // 列表来自旁路来源，或为何没有列表
  request: string // 产出该结果的实际请求，如 "GET https://…/models"
}

/**
 * 判断消息是否为 event 类型
 */
export function isEventMessage(m: Message): boolean {
  return m.kind === 'event'
}

/**
 * 从消息中解析 TimelineEventMeta。
 * 仅当消息类型为 event 且 Metadata 不为空时返回事件；否则返回 null。
 */
export function parseEventMeta(m: Message): TimelineEventMeta | null {
  if (m.kind !== 'event' || !m.metadata) return null
  return m.metadata
}

/* ============================================================
   全局发现台账（GET /findings，跨 task/host，人工下发 + 代理捕获全量 + triage）
   ============================================================ */
// FindingTarget 是 finding.target jsonb 的常见形态（LLM 自决，字段可缺）。
export interface FindingTarget {
  path?: string
  method?: string
}
// FindingRow 是台账一行：发现主体 + 派生 source + triage 处置态 + 聚合计数。
export interface FindingRow {
  id: string // uuid 内部主键（drawer/URL 用，不在列表直显）
  seq: number // 对外顺序号（bigserial，列表 # 列直显，报告/会话可引用）
  severity: string
  summary: string
  host: string
  class: string // 发现类型：台账词表的取值（词表之外的与未给出的为 other）
  class_name: string // 类型展示名
  cwe: string // 类型对应的 CWE 编号（如 CWE-89）；没有合适编号的为空
  remediation?: string
  target?: FindingTarget
  // evaluation 是复现门证据链 jsonb：第一层 judge_reasoning/verification_tier/
  // evidence{对照/验证请求 + assert_reasons 断言明细}，前端证据链区渲染。
  evaluation?: Record<string, unknown>
  // repro 是机器可验的复现配方 jsonb（{kind, recipe:{request,baseline?},
  // assert}）——复现步骤区的数据源。
  repro?: Record<string, unknown>
  source: Source // JOIN assignment 派生
  task_id?: string // 产出本发现的任务（详情跳转用）
  result_node_id?: string // 坐实本发现的结果节点（跳到探索图时定位到它；历史记录可能没有）
  conversation_id?: string // 关联会话（详情跳转用；无会话为空）
  status: string // open/confirmed/fixed/false_positive/accepted
  triage_note?: string
  triaged_at?: string | null // 未处置为 null
  created_at: string
}
// 台账筛选参数（全为可选，省略=不筛该维度）+ 分页。
export interface FindingFilters {
  task?: string // 范围：只看这个任务的发现（从任务及其它页面跳来）
  conversation?: string // 范围：只看这个对话的发现（从对话跳来）
  search?: string // 关键词：发现摘要、主机、路径、所属任务的目标（服务端检索）
  host?: string
  severity?: string
  class?: string // 发现类型
  status?: string
  source?: string
  page?: number // 1-based
  size?: number
}

// GET /findings/classes：台账「类型」筛选的选项——出现过的发现类型、展示名与发现数。
export interface FindingClassFacet {
  class: string
  name: string
  count: number
}

// GET /findings/tasks：台账「任务」筛选的选项——有发现的任务（按最近一次发现倒序）。
export interface FindingTaskFacet {
  id: string
  goal: string
  created_at: string // 任务创建时间：同一目标常被反复下发，目标相同的任务靠它区分
  count: number // 当前其它筛选下该任务的发现数
}

// GET /findings 分页响应：seq desc（最新优先）+ 同筛选口径的全局 total。
export interface FindingListResponse {
  findings: FindingRow[]
  total: number
  page: number
  size: number
}

/* ============================================================
   模型调用记录（列表 GET /model-calls + 统计 stat + 分面 facets + 单条 :id）
   列表/详情接口分离：列表不带 messages/result（大字段，未用不传），
   详情走 GET /model-calls/:id 按需拉。
   筛选（q/role/model/仅错误/时间范围）由服务端做，统计与列表吃同一套参数。
   ============================================================ */
// ModelCallSummary 是列表行——不含 messages/result。
export interface ModelCallSummary {
  id: number
  agent_run_id: string | null
  task_id: string | null
  conversation_id: string | null // 派生字段（JOIN conversation），对话标识
  assignment_id: string | null // 派生字段（JOIN task），批次标识
  provider: string
  model: string
  in_tokens: number
  out_tokens: number
  cached_tokens: number
  latency_ms: number
  finish_reason: string
  error_message: string
  error_kind: string
  role: string // 调用者角色：planner / executor / evaluator / monitor / assistant（助手的回答、意图分类与会话标题），以及不在认知循环里的 compaction / distill
  created_at: string
}
// ModelCallDetail 是点击钻取的完整行（messages/result 为后端 inline jsonb，结构不定 → unknown）。
// source 是下发来源 direct|proxy（详情 JOIN assignment 派生）——对话跳转按钮据此定 tab。
export interface ModelCallDetail extends ModelCallSummary {
  messages: unknown
  result: unknown
  source?: Source | '' // 无关联批次（如独立调用）为空串
}
export interface ModelCallListResponse {
  total: number // 跨页总数（对齐流量/发现模块的 offset 分页口径）
  page: number
  size: number
  items: ModelCallSummary[]
}
// ModelCallSearchStat 是 GET /model-calls/stat 的当前筛选合计
// （整个筛选结果集，与翻页无关）——审计页统计 chip 数据源。
export interface ModelCallSearchStat {
  calls: number
  in_tokens: number
  out_tokens: number
  cached_tokens: number
  latency_ms: number
}
// ModelCallFilters 是前端持有的筛选态，序列化进 query 后由服务端筛。
export interface ModelCallFilters {
  /** 范围：从任务或对话跳来时只看它名下的调用（二者至多一个非空，见 features/relations/scope.ts） */
  task?: string
  conversation?: string
  role: string
  model: string
  onlyErr: boolean
  start: string // RFC3339；空 = 不限
  end: string
}

/* ============================================================
   流量模块（GET /traffic 系列）
   proxy_traffic：代理捕获的真实用户流量，按 host 归属、先于 task。只读浏览。
   列表/详情分离：列表瘦摘要（不含 body/headers），详情按需拉完整原文。
   筛选（host/method/path/status 范围）由服务端做，offset 分页。
   ============================================================ */
// TrafficSummary 是流量列表行——不含 body/headers（大字段列表页不展示）。
// url 为完整请求 URL（列表 url 列直显）；content_type 为响应主类型（列表 content-type 列 + 筛选命中值）。
export interface TrafficSummary {
  id: number // bigserial 抓包序号，列表 # 列直显（稳定可引用）
  host: string
  method: string
  path: string
  url: string
  content_type: string
  status_code: number
  resp_len: number // 响应体字节数，列表「长度」列（humanBytes 格式化）
  captured_at: string
}
// TrafficConsumer 是消费本条流量的代理捕获 task（M:N），附解析出的会话 id 供 chip 跳转。
export interface TrafficConsumer {
  task_id: string
  host: string
  status: string // 任务状态 active / completed / aborted
  source: string // 下发来源（对话落在哪个标签页）
  conversation_id: string // 任务的对话；空表示没有对话
  finding_count: number // 任务的发现数（为 0 时不放「发现」）
}
// TrafficDetail 是点击钻取的完整行——整条 raw 报文文本（请求行/头/体一体）。
// url / content_type 继承自 TrafficSummary（content_type 驱动 Pretty 美化）。
export interface TrafficDetail extends TrafficSummary {
  request_raw: string // 整条请求报文原文（唯一存储，无冗余拆分字段）
  response_raw: string // 整条响应报文原文
  // 消息体被采集上限截断处：报文里的消息体只是前这么多字节；0 = 采全了
  request_body_truncated_at: number
  response_body_truncated_at: number
  consumed_by: TrafficConsumer[] // 消费本条的代理捕获 task；空数组=未消费
}
export interface TrafficListResponse {
  items: TrafficSummary[]
  total: number // 同筛选口径的全局总行数
  page: number
  size: number
}
// TrafficFilters 是前端持有的筛选态，序列化进 query 后由服务端筛。
//   - method     ：HTTP 方法等值
//   - contentType：响应 Content-Type 主类型等值（下拉 facet）
//   - statusClass：状态码大类 '' | '2' | '3' | '4' | '5'（映射 status_min/max 区间）
//   - search     ：一个搜索框跨 host + url 通配（'*'），空=不筛
//   - since/until：captured_at 时间区间（RFC3339；datetime-local → toISOString）
export interface TrafficFilters {
  method: string
  contentType: string
  statusClass: string
  search: string
  since: string
  until: string
}

/* ============================================================
   凭证库（GET/PUT/DELETE /credentials…）
   永久存储、无 TTL；值全量明文（操作台语义）。
   ============================================================ */

/** 单条凭证（注入位置 + 键值）。 */
export interface CredentialEntry {
  type: 'headers' | 'query' | 'body' | string
  key: string
  value: string // 全量明文
}

/** 登录身份（真实登录用户名 + 凭证集）+ 详情视图派生字段（kind/task_id/task_status 由用户名派生）。
 *  主机不落在身份载荷里——展示一律取行上的 host（存储键归一的 host[:port]）。 */
export interface CredentialIdentity {
  username: string
  role: string
  credentials: CredentialEntry[]
  created_at?: string
  updated_at?: string
  kind?: 'session' | 'persistent'
  task_id?: string
  task_status?: string // active/completed/aborted/failed/gone
}

/** 凭证列表行：一个登录身份连同它所在的 host（存储键归一的 host[:port]）。 */
export interface CredentialListItem extends CredentialIdentity {
  host: string
}

/* ============================================================
   系统配置（GET/PATCH /settings/:group，group = compaction | runtime | proxy_filter）
   三组业务旋钮，各字段与后端 settingstore 的 json tag 一一对应。
   写经后端失效广播：compaction/runtime 令 runner 现读即生效，
   proxy_filter 触发 proxy 进程热换流量过滤链（无需重启）。
   ============================================================ */

// SettingsGroup 是系统设置分组，取值即接口路由段与数据库分组键。
export type SettingsGroup = 'compaction' | 'runtime' | 'proxy_filter'

// CompactionSettings 上下文压缩旋钮：ReAct 循环按「历史 token 预算」压上下文——
// 预算 = 比例 × 本角色路由 provider 的 context_window，超预算的前缀被裁并蒸馏成纪要。
export interface CompactionSettings {
  planner_context_ratio: number // 规划链路历史预算占比，>0 且 ≤0.9
  executor_context_ratio: number // 执行链路历史预算占比，>0 且 ≤0.9
  evaluator_context_ratio: number // 评估链路历史预算占比，>0 且 ≤0.9
  monitor_context_ratio: number // 监察链路历史预算占比，>0 且 ≤0.9
}

// RuntimeSettings 工具运行时旋钮。
export interface RuntimeSettings {
  step_tool_timeout_seconds: number // command_run 超时钳制上限秒（LLM 自传 timeout_seconds 的上界），>0
  step_llm_timeout_seconds: number // 单步 LLM 看门狗超时秒，>0
  tool_output_window_bytes: number // 单条工具结果进上下文的窗口字节：超过时留开头与结尾、中间省略（运行时统一收口），>0 且 ≤100000
}

// ProxyFilterSettings 代理流量过滤规则（黑白名单 + body 上限）。
export interface ProxyFilterSettings {
  allow_hosts: string[] // 非空则仅放行这些 host（白名单）
  exclude_methods: string[] // 排除的 HTTP 方法
  exclude_hosts: string[] // 排除的 host（黑名单）
  exclude_upgrade_protocols: string[] // 排除的 Upgrade 协议
  exclude_suffixes: string[] // 排除的 URL 后缀
  exclude_content_types: string[] // 排除的 Content-Type
  exclude_status_codes: number[] // 排除的响应状态码
  max_request_body_bytes: number // 请求体切片上限字节，>0
  max_response_body_bytes: number // 响应体切片上限字节，>0
}

export interface SettingsByGroup {
  compaction: CompactionSettings
  runtime: RuntimeSettings
  proxy_filter: ProxyFilterSettings
}

// SettingsDetail 是一组设置的生效值、出厂默认与各已自定义字段状态。
export interface SettingsDetail<T> {
  values: T
  defaults: T
  overrides: Overrides
}


/* ============================================================
   任务模块（GET/POST /tasks…）
   ============================================================ */

// TaskSummary 是任务列表/详情行：task 本体 + 派生列。
//   - assignment_index/total：批内序号/总数（1 assignment → N task 的 fan-out 关系）
//   - source：direct 人工下发 / proxy 代理捕获——定时克隆（scheduled=true）同归人工下发
//   - scheduled/schedule_id/cron：定时模板触发标记 + 来源模板 id + cron 表达式（模板删除后三者回落为非定时）
//   - round_count：认知循环推理轮数（与对话时间线「第 N 轮」同口径；没有对话就数不到，是 0）
//   - conversation_id：1 task : 1 对话 的跳转链接（对话已删除或代理捕获没建成对话时为空）
export interface TaskSummary {
  id: string
  goal: string // 任务目标（智能体看到的目标全文，可在运行中调整）
  target_host: string // 目标的主机（目标的派生：网址优先，其次裸 IPv4 与带端口的主机名）
  status: string // active | completed | aborted
  paused: boolean // 暂停中（仅 active 有意义）
  assignment_id: string
  assignment_title: string // 批次名（写入时确定，不为空）
  batch_constraints: string // 批次约束（空 = 只遵守通用约束）
  pending_approvals: number // 等人处理的审批数（任务进行中才有）
  assignment_index: number
  assignment_total: number
  source: Source
  scheduled: boolean
  schedule_id: string // 来源定时模板 id（非定时为空）
  cron: string
  conversation_id: string
  scenario: string // 建任务时选定的场景 code（空 = 无场景）
  scenario_name: string // 场景名称快照
  scenario_deleted: boolean // 场景此后已被删除（任务照常使用自己的快照）
  finding_count: number // 任务的发现总数（各档之和）
  findings_by_severity: Record<string, number> // 发现数按严重度分档，只有不为 0 的档
  round_count: number
  tokens_in: number // 累计 LLM 输入 tokens
  tokens_out: number // 累计 LLM 输出 tokens
  created_at: string
  ended_at: string | null
  ending: TaskEnding // 结束原因（进行中为空）：同是已完成，规划收敛与动作预算用尽是两种结局
  ending_note: string // 结束原因的说明（出错的原因、超时的阶段……；可空）
}

/** 任务因何结束（与后端 task.Ending 同一词表）：converged / budget 落 completed，其余落 aborted；进行中为空 */
export type TaskEnding = '' | 'converged' | 'budget' | 'timeout' | 'stopped' | 'failed' | 'retries' 

export interface TaskListResponse {
  items: TaskSummary[]
  total: number
  page: number
  size: number
}

// TaskFilters：task / conversation 范围（只看这个任务 / 这个对话的任务，从其它页面跳来）/
// source 等值 / status 等值 / search 跨目标+批次名 子串 /
// since+until 创建时间范围（RFC3339，datetime-local 本地值转 ISO）。
export interface TaskFilters {
  task: string
  conversation: string
  source: string
  status: string
  search: string
  since: string
  until: string
}

// ScheduleRow 是定时模板（GET /schedules）：到点按 briefs 每条展开一个任务。
// enabled=false 时不触发；重新启用后 next_run_at 从当时起按 cron 重算（停用期间错过的不补跑）。
export interface ScheduleRow {
  id: string
  title: string
  description: string
  cron: string // 5 段 cron
  enabled: boolean
  scenario: string // 到点建任务所用的场景 code（空 = 无场景）
  constraints: string // 每次触发复制进新批次的批次约束（空 = 只遵守通用约束）
  briefs: string[]
  next_run_at: string | null
  last_run_at: string | null
  created_at: string
}

// TaskCreateRequest 是「新建任务」弹层提交体：每行一个任务目标。
export interface TaskCreateRequest {
  title: string // 批次名称（定时下发时即模板名）
  description?: string // 定时模板的描述（只随 cron 提交）
  briefs: string[] // 每行一个任务目标
  cron: string // 空 = 立即下发；非空 = 定时模板（5 段 cron）
  scenario?: string // 场景 code；空串 = 无场景；不带 = 服务端缺省场景
  constraints?: string // 批次约束：这一批任务要守住的边界（空 = 只遵守通用约束）
}

// TaskCreateResponse 两种形态按 scheduled 分流，不合并成一个全是可选字段的结构：定时下发只建模板，
// 此刻一个任务都没建，没有任务数与任务清单（曾经也带 task_count = 模板里几条目标，读的人以为任务已经建出来了）。
export type TaskCreateResponse =
  | { scheduled: true; schedule_id: string; next_run_at: string } // 定时：模板 id + 首次触发时间
  | {
      scheduled: false
      assignment_id: string // 立即下发：批次 id
      task_count: number // 建了几个任务
      tasks: { task_id: string; conversation_id: string }[]
    }

// ── 日志查看 ─────────────────────────────────────────────────────────────

// LogEntry 是一行日志（logx JSON lines 的解析形态）。file 是它来自哪个日志文件（视图单位、行的
// 身份：单份是组件名，多副本是 <组件>-<副本>），service 是写它的那个包；offset 是行首在文件中的
// 字节偏移，作为增量轮询的续读游标；fields 收业务扩展键（task_id 等）。
export interface LogEntry {
  offset: number
  file: string
  time: string
  level: string
  service: string
  instance: string
  caller?: string
  message: string
  error?: string
  fields?: Record<string, unknown>
}

// LogProcessInfo 是一份日志文件的概况；component 是它所属的组件（多副本时同一组件有几个文件）。
export interface LogProcessInfo {
  name: string
  component: string
  size_bytes: number
  mod_time: string
  instances: string[]
}

// LogCursor 是一个日志文件的续读点：file 是读到的那个文件的身份（不解读，原样回传），offset 是字节偏移。
export interface LogCursor {
  file: string
  offset: number
}

export interface LogReadResponse {
  entries: LogEntry[] // 跨文件按时间升序
  cursors: Record<string, LogCursor> // 每个日志文件的续读点（下轮 cursor 参数回传）
  reset: string[] // 游标已作废（文件轮转/截断）、本响应从文件开头重取的文件
  truncated: string[] // 只扫到尾窗口/超限丢旧行的文件（「窗口外未加载」提示用）
}

// LogFilters：组件/实例/级别等值 + 跨消息子串；空串 = 不筛。
export interface LogFilters {
  process: string
  instance: string
  level: string
  search: string
}

// ProxyStatus 是代理的运行状态（GET /proxy，控制台「代理接入」）。代理从未运行过时 state=offline、
// 各时刻为 null、public_addr 与 ca_fingerprint 为空。
export interface ProxyStatus {
  state: 'online' | 'offline'
  last_seen_at: string | null // 最后一次心跳
  started_at: string | null
  last_request_at: string | null // 最近收到请求（被过滤掉的也算）
  public_addr: string // 「主机:端口」，或以「:」开头只有端口（主机即控制台所在主机）
  ca_fingerprint: string // 根证书 SHA-256 指纹，冒号分隔
}
