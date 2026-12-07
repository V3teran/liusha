// Package runtime 实现 Agent 运行时：ReAct (Reasoning + Acting) 循环、
// 消息压缩链（MessageModifierChain）与检查点策略。
package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/V3teran/liusha/internal/framework/llm"
	"github.com/V3teran/liusha/internal/registry"
)

// ReActRuntime 是 ReAct (Reasoning + Acting) 循环的运行时。
//
// ReAct 模式：
// 1. Thought（思考）：LLM 分析当前状态，决定下一步行动
// 2. Action（行动）：执行工具调用
// 3. Observation（观察）：获取工具执行结果
// 4. 循环直到得出最终答案
//
// 核心能力：
// - 自动管理消息历史（追加用户消息、助手消息、工具结果）
// - 工具注册和调用（支持函数调用）
// - 循环控制（最大迭代次数、提前终止）
// - 消息压缩（超过上下文窗口时自动压缩历史）
// - 挂起与接着跑（见 suspend.go）
type ReActRuntime interface {
	// Run 运行 ReAct 循环：从头开始，或从一次挂起处接着跑（ReActConfig.Resume）
	Run(ctx context.Context, config *ReActConfig) (*ReActResult, error)

	// RegisterTool 注册工具
	RegisterTool(tool registry.Tool) error

	// ExecuteTool 在循环之外执行一次工具调用，口径与循环内相同
	ExecuteTool(ctx context.Context, call llm.ToolCall) (string, error)
}

// ReActConfig 是 ReAct 运行时的配置
type ReActConfig struct {
	// 目标（用户的原始请求）
	Objective string

	// 系统提示（可选，用于设定 Agent 角色）。排在消息历史的最前。沿用的历史（InitialHistory）与
	// 检查点（Resume）都不带系统提示：它每次运行现组装，只认这里给的。
	SystemPrompt string

	// LLM 提供者
	LLMProvider llm.Provider

	// 最大迭代次数（防止无限循环；<=0 = 不设限，上限由调用方配置唯一决定）
	MaxIterations int

	// InitialHistory 是沿用的一段对话：接着它开始本次运行，Objective 作为新的用户消息接在
	// 后面（如就刚才的对话追问一句）。其中的系统提示被忽略，见 SystemPrompt。
	InitialHistory []llm.Message

	// Resume 从一次挂起处接着跑；nil = 从头开始。给了它 Objective 必须留空——目标已在挂起时的
	// 对话里；InitialHistory 也不能给。接着跑是一次新的运行：迭代上限与止损计数从头算。
	Resume *Resume

	// 提前终止条件（返回 true 时停止循环）
	EarlyStopCondition func(thought string) bool

	// AbortCheck 是外部中止探测（如动作在执行途中被收回）：callLLM 前与每个工具
	// 执行前检查，命中即注入说明并停止——外部止血不必等迭代边界，长生成/
	// 长工具期间的延迟从「整迭代」降到「当前步骤」。nil=无外部中止源。
	AbortCheck func() bool

	// MaxConsecutiveToolFailures 是连续工具失败止损阈值：连续失败达到该数
	// 即终止本轮 ReAct（环境有障碍时避免 LLM 无限挣扎烧 token），把已收集的
	// 观察交回上层判定。<=0 用默认值 8。
	MaxConsecutiveToolFailures int

	// 回调函数
	OnThought func(thought string)
	// OnThoughtDelta 是思考文本的流式增量回调（驱动前端打字机）。非空时本轮
	// 调用走 Provider.Stream 并逐段回调；Provider 不支持流式时自动降级 Complete
	// （此时只有整段 OnThought，无增量）。与 OnThought 的分工：Delta 逐段、
	// Thought 每轮一次携完整文本。
	OnThoughtDelta func(chunk string)
	// OnThinkingDelta 是扩展思考（模型内部 CoT，anthropic thinking block）的
	// 流式增量回调——与 OnThoughtDelta 分道：思考先流、正文后流，前端分两个
	// 展示区（思考折叠区 + 正文打字机）。可空 = 调用方不消费思考流。
	OnThinkingDelta func(chunk string)
	OnAction        func(action *Action)
	OnObservation   func(observation string)
	OnIteration     func(iteration int, status IterationStatus)

	// 温度参数（0-1，控制随机性）
	Temperature float64

	// 最大 Token 数
	MaxTokens int

	// ToolOutputWindowBytes 是单条工具结果进上下文的窗口（字节，>0 启用）：超过时留开头与结尾、
	// 中间省略并写明省掉多少。这是工具结果进上下文前唯一的尺寸关口（工具自己不裁剪），一步里
	// 各条结果的合计另有限额（见 fitStepOutputs）——不撑爆上下文预算、不撞长度校验哨兵弄死整轮。
	// 没给（仅测试）或给得超过单条消息的硬上限时按硬上限。
	ToolOutputWindowBytes int

	// 是否启用流式输出
	// MessageModifierChain 是消息修改链（压缩、校验等）。链产出收敛回权威
	// 消息历史（检查点语义）：压缩后的紧凑基座即此后追加的底座，被裁前缀与
	// 其纪要一次性出清，不随每次调用重复压缩。
	MessageModifierChain *MessageModifierChain

	// 中间件链（在每次迭代前后执行，用于检测循环、目标偏离等异常）
	MiddlewareChain *MiddlewareChain

	// 结构化输出格式（可选）。终稿没通过验收、或迭代达到上限时，运行时请模型收尾：配了
	// 输出格式就按它要（重申契约），没配就只要一份总结。
	OutputFormatPrompt string // 输出格式的 prompt 模板
	OutputFormatSchema string // JSON Schema 示例（嵌入到 prompt 中）

	// OutputCheck 是终稿的验收：模型自然停止时，运行时把它写下的终稿交给它判——返回 nil
	// 即满足输出契约，原样交付；返回错误即不合格，错误说明随收尾请求交还模型，重述一次。
	// 验收应当就是调用方的解析器本身：各调用方都能从「说明文字 + JSON」里取出 JSON，
	// 模型在 JSON 前后写的说明不是不合格。只看终稿是否以 JSON 开头会把这类终稿打成
	// 不合格、白花一次重述（实测评估者 13%、执行者 7% 的模型调用是这样多出来的）。
	// 配了输出格式就必须给出（Validate）：收尾时按契约重申，就得能按契约验收。
	OutputCheck func(finalAnswer string) error
}

// wantsOutputFormat 判断这次运行是否配了输出格式。
func (c *ReActConfig) wantsOutputFormat() bool {
	return c.OutputFormatPrompt != "" || c.OutputFormatSchema != ""
}

// checkFinalAnswer 判定模型自然停止时写下的终稿能不能原样交付：能返回空串，不能返回原因
// （一句话，随收尾请求交还模型）。没有输出契约的运行（结论经工具发出，终稿只是叙述）
// 写下就算。
func (c *ReActConfig) checkFinalAnswer(answer string) string {
	if c.OutputCheck == nil {
		return ""
	}
	if err := c.OutputCheck(answer); err != nil {
		return fmt.Sprintf("上一版终稿没通过验收（%v）。", err)
	}
	return ""
}

// ReActResult 是 ReAct 循环的执行结果
type ReActResult struct {
	// 最终答案
	FinalAnswer string

	// FinalThinking 是最终轮的扩展思考原文（模型内部 CoT；供会话时间线落库，
	// 与 FinalAnswer 一道构成该轮的完整产出一一正文是结论、思考是过程）。
	FinalThinking string

	// Usage 是本轮所有 LLM 调用的 token 累计（时间线每步用量 chip 的数据源；
	// 每次 callLLM 后累加，含工具循环里的全部迭代）。
	Usage llm.Usage

	// Model 是本轮绑定的模型标识（provider 侧 ModelID；供审计/展示归属）。
	Model string

	// ElapsedMs 是本轮 Run 的墙钟耗时（含 LLM 与工具执行——「这一步我等了多久」）。
	ElapsedMs int64

	// 消息历史
	MessageHistory []llm.Message

	// 迭代次数
	Iterations int

	// 执行状态
	Status ReActStatus

	// 错误信息
	Error error

	// 执行轨迹（每次迭代的详情）
	Trace []*IterationTrace

	// InternalError 是运行时内部非致命错误的最近一次记录（nil=无）。
	// 此类错误不中断 ReAct（如强制结构化输出失败），但不无声丢弃。
	InternalError error

	// Suspension 非 nil 表示本次运行被一个工具挂起（Status 为 ReActStatusSuspended）：没有终稿，
	// MessageHistory 停在发起挂起的那条工具调用上、缺它的结果。调用方保存它的 Checkpoint，
	// 等到外部输入后以两者接着跑（ReActConfig.Resume）。
	Suspension *Suspension
}

// Suspension 是一次挂起：哪个工具调用要求挂起、它交给调用方的内容，与接着跑所需的检查点。
type Suspension struct {
	ToolCallID string
	ToolName   string
	// Payload 是挂起的工具交给调用方的内容：它在等什么、关于这次等待的说明，原样交出。
	Payload json.RawMessage
	// Checkpoint 是从这次挂起处接着跑所需的检查点，运行时生成：调用方原样保存，继续时经
	// ReActConfig.Resume 交回。内容对调用方不透明。
	Checkpoint json.RawMessage
}

// Resume 是从一次挂起处接着跑的输入（ReActConfig.Resume）。
type Resume struct {
	// Checkpoint 是挂起时交出的检查点（Suspension.Checkpoint），原样交回。
	Checkpoint json.RawMessage
	// Result 是外部输入：作为挂起的那个调用的工具结果交给模型。
	Result string
}

// ReActStatus 执行状态
type ReActStatus string

const (
	// ReActStatusSuccess 成功得出答案
	ReActStatusSuccess ReActStatus = "success"

	// ReActStatusMaxIterations 达到最大迭代次数
	ReActStatusMaxIterations ReActStatus = "max_iterations"

	// ReActStatusError 执行出错
	ReActStatusError ReActStatus = "error"

	// ReActStatusCancelled 被取消
	ReActStatusCancelled ReActStatus = "cancelled"

	// ReActStatusSuspended 被工具挂起，等外部输入后继续（见 ReActResult.Suspension）
	ReActStatusSuspended ReActStatus = "suspended"
)

// Action 是单次工具调用的行动
type Action struct {
	// 工具调用信息
	ToolCall llm.ToolCall

	// 思考过程（LLM 的推理）
	Thought string

	// 时间戳
	Timestamp int64
}

// IterationTrace 是单次迭代的执行轨迹
type IterationTrace struct {
	// 迭代序号
	Iteration int

	// 思考内容（模型正文）
	Thought string

	// 扩展思考内容（模型内部 CoT；正文为空时供循环检测读取）
	Thinking string

	// 执行的动作
	Actions []*Action

	// 观察结果
	Observations []string

	// 本次迭代状态
	Status IterationStatus

	// 开始/结束时间
	StartTime int64
	EndTime   int64
}

// IterationStatus 迭代状态
type IterationStatus string

// IterationStatus 枚举。
const (
	// IterationStatus 枚举。
	IterationStatusRunning   IterationStatus = "running"
	IterationStatusCompleted IterationStatus = "completed"
	IterationStatusFailed    IterationStatus = "failed"
)

// Validate 验证配置的合法性
func (c *ReActConfig) Validate() error {
	if c.Resume == nil && c.Objective == "" {
		return fmt.Errorf("目标（Objective）不能为空")
	}

	if c.LLMProvider == nil {
		return fmt.Errorf("LLM 提供者不能为空")
	}

	if c.Resume != nil {
		if c.Objective != "" {
			return fmt.Errorf("从挂起处接着跑（Resume）时不再给目标（Objective）：目标已在挂起时的对话里")
		}
		if len(c.InitialHistory) > 0 {
			return fmt.Errorf("Resume 与 InitialHistory 不能同时给：历史已在检查点里")
		}
		if strings.TrimSpace(c.Resume.Result) == "" {
			return fmt.Errorf("从挂起处接着跑（Resume）必须给出外部输入（Result）")
		}
	}

	// 配了输出格式就必须给出验收：没有验收方，运行时无从判断终稿合不合格。
	if c.wantsOutputFormat() && c.OutputCheck == nil {
		return fmt.Errorf("配了输出格式（OutputFormatPrompt / OutputFormatSchema）就必须给出终稿验收（OutputCheck）")
	}

	// MaxIterations<=0 合法：= 不设限（上限完全由调用方配置决定，运行时不二次封顶）。

	// Temperature 合法下界为 0（贪心解码）；上界因协议族而异，
	// 由 Provider 侧约束，运行时只拒绝负值。
	if c.Temperature < 0 {
		return fmt.Errorf("温度参数不能为负数")
	}

	return nil
}

// AddSystemMessage 添加系统消息
func (r *ReActResult) AddSystemMessage(content string) {
	r.MessageHistory = append(r.MessageHistory, llm.Message{
		Role:    llm.RoleSystem,
		Content: content,
	})
}

// AddUserMessage 添加用户消息
func (r *ReActResult) AddUserMessage(content string) {
	r.MessageHistory = append(r.MessageHistory, llm.Message{
		Role:    llm.RoleUser,
		Content: content,
	})
}

// AddAssistantMessage 添加助手消息。thinking 是该轮的扩展思考块（anthropic
// 多轮 tool_use 规范回传用；无思考为 nil）。
func (r *ReActResult) AddAssistantMessage(content string, toolCalls []llm.ToolCall, thinking *llm.ThinkingBlock) {
	r.MessageHistory = append(r.MessageHistory, llm.Message{
		Role:      llm.RoleAssistant,
		Content:   content,
		ToolCalls: toolCalls,
		Thinking:  thinking,
	})
}

// AddToolMessage 添加工具消息
func (r *ReActResult) AddToolMessage(toolCallID, content string) {
	r.MessageHistory = append(r.MessageHistory, llm.Message{
		Role:       llm.RoleTool,
		Content:    content,
		ToolCallID: toolCallID,
	})
}

// ExtractFinalAnswer 从消息历史中提取最终答案
// 最终答案是最后一条不包含工具调用的助手消息
func (r *ReActResult) ExtractFinalAnswer() string {
	for i := len(r.MessageHistory) - 1; i >= 0; i-- {
		msg := r.MessageHistory[i]
		if msg.Role == llm.RoleAssistant && len(msg.ToolCalls) == 0 && msg.Content != "" {
			return msg.Content
		}
	}
	return ""
}
