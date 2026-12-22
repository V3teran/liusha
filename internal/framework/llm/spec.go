// Package llm 实现 LLM 抽象层：Router 分档路由、Provider 适配、重试与降级。
// 框架层自包含，不 import 业务配置包。
// spec.go — Router 的配置契约（框架层自包含，不 import 业务配置包）。
//
// 解耦口径：框架只认「已解析」的连接参数（ProviderSpec.APIKey 为明文密钥）；
// 密钥解密（EncryptedAPIKey/ENV 回退）与 DB schema 是业务侧（internal/llmconfig）
// 的职责，经 RouterStore 适配层注入。框架层因此不感知 crypto 与存储。
package llm

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// ProviderSpec 是构造一个 Generator 所需的全部连接参数（密钥已解析）。
type ProviderSpec struct {
	Code    string // provider 标识（日志/审计用；列名 llm_provider.code）
	Type    string // 协议类型：openai_chat_completions | anthropic
	BaseURL string
	Model   string
	APIKey  string // 明文密钥（业务侧解析后传入；框架不落盘不记录）
	// AuthScheme 是密钥的携带方式；空 = 协议标准方式（见 DefaultAuthScheme）。
	AuthScheme AuthScheme
	// OutputLimitParam 是 OpenAI Chat Completions 协议声明输出上限的字段；空 = max_tokens。
	// 上游明确拒绝时生成器会自适应切换（见 requestCompat）。Anthropic Messages 协议不消费。
	OutputLimitParam OutputLimitParam
	MaxTokens        int
	SupportsVision   bool
	// ReasoningEffort 是推理模型的思考深度；空 = 没设置（不下发这个参数，按模型自己的默认）。
	ReasoningEffort ReasoningEffort
	// ContextWindow 是模型的上下文窗口（token 数）。上下文压缩预算的基准：
	// 历史预算 = 比例 × ContextWindow；0 = 未知（消费方回退内置兜底）。
	ContextWindow int
	// Concurrency 是这一行所在账号的同时在途请求上限（0 = 不限）。账号由服务地址 + 密钥派生：
	// 同一账号上的多个 provider 共用一份名额，上限取其中声明的较小者。
	Concurrency int
}

// 协议类型常量——取值是「厂商 + 接口名」：同一家有多种协议时只写厂商分不清。这是 wire 契约的
// 唯一出处：库表 CHECK、业务侧（llmconfig）与前端的取值都以它为准，不在别处再抄一份。
const (
	ProviderTypeOpenAIChatCompletions = "openai_chat_completions"
	ProviderTypeOpenAIResponses       = "openai_responses"
	ProviderTypeAnthropicMessages     = "anthropic_messages"
)

// ProviderTypes 是全部协议取值（校验与提示共用这一个出处）。
var ProviderTypes = []string{ProviderTypeOpenAIChatCompletions, ProviderTypeOpenAIResponses, ProviderTypeAnthropicMessages}

// ReasoningEffort 是推理模型的思考深度：模型在回答前投入多少推理。它是档位而不是 token 预算——
// 各家都已从「给思考分配多少 token」转向「给一个档位，由模型自己决定想多少」。按 token 的旧参数
// （budget_tokens）在新模型上已被弃用或直接拒绝，别家也从来没有过。
//
// 四档由低到高：低 / 中 / 高 / 最高。各家叫法不同，适配器按协议映射——OpenAI 两种协议与
// Anthropic、GLM 都认 low / medium / high，最高一档叫 max（个别模型叫 xhigh，没有 max）。
// 「无」不是一个档位：liusha 的三档调用都受益于思考，不思考的模型留空即可，由它自己的默认决定。
type ReasoningEffort string

const (
	ReasoningEffortLow    ReasoningEffort = "low"
	ReasoningEffortMedium ReasoningEffort = "medium"
	ReasoningEffortHigh   ReasoningEffort = "high"
	ReasoningEffortMax    ReasoningEffort = "max"
)

// ReasoningEfforts 是全部档位，由低到高（校验与界面共用这一个出处）。
var ReasoningEfforts = []ReasoningEffort{ReasoningEffortLow, ReasoningEffortMedium, ReasoningEffortHigh, ReasoningEffortMax}

// Valid 报告 e 是不是合法取值：空（没设置）或档位表里的一个。
func (e ReasoningEffort) Valid() bool {
	return e == "" || slices.Contains(ReasoningEfforts, e)
}

// ReasoningEffortNames 是全部档位的取值名，由低到高；校验提示列出可取的值时用。
func ReasoningEffortNames() []string {
	names := make([]string, 0, len(ReasoningEfforts))
	for _, e := range ReasoningEfforts {
		names = append(names, string(e))
	}
	return names
}

// forCall 是这次调用下发的思考深度：调用方另选了就用它，否则是成员的缺省。另选的取值在这里校验——
// 它来自人的选择，不经模型配置保存时的那道校验；非法就报错，不悄悄退回缺省。
func (e ReasoningEffort) forCall(chosen ReasoningEffort, adapter string) (ReasoningEffort, error) {
	if chosen == "" {
		return e, nil
	}
	if !chosen.Valid() {
		return "", chosen.invalidErr(adapter)
	}
	return chosen, nil
}

// invalidErr 是取值不在档位表里时的报错（调用方冠以适配器名）。
func (e ReasoningEffort) invalidErr(adapter string) error {
	return fmt.Errorf("%s: 非法思考深度 %q（应为 %s 之一或不设置）", adapter, e, strings.Join(ReasoningEffortNames(), " / "))
}

// AuthScheme 是出站请求携带密钥的方式。它与协议正交：协议决定报文格式与端点路径，
// 鉴权方式只决定凭据头——同一协议的不同服务（官方、各家兼容端点、中转网关）可能
// 只认其中一种，由测试连接实测后记录在 provider 上。
type AuthScheme string

// 鉴权方式（wire 契约的唯一出处，业务侧经 llmconfig 取用）。
const (
	AuthBearer  AuthScheme = "bearer"    // Authorization: Bearer <key>（OpenAI 协议的标准方式）
	AuthXAPIKey AuthScheme = "x-api-key" // x-api-key: <key>（Anthropic 协议的标准方式）
)

// DefaultAuthScheme 返回协议的标准鉴权方式。
func DefaultAuthScheme(protocol string) AuthScheme {
	if protocol == ProviderTypeAnthropicMessages {
		return AuthXAPIKey
	}
	return AuthBearer
}

// OutputLimitParam 是协议声明单次输出上限所用的请求字段。OpenAI Chat Completions 下多数服务
// 认 max_tokens，部分推理模型只认 max_completion_tokens——由测试连接实测后记录；其余协议只有
// 一个字段（Anthropic Messages 的 max_tokens、OpenAI Responses 的 max_output_tokens），随协议定。
type OutputLimitParam string

// 输出上限字段（wire 契约的唯一出处，业务侧经 llmconfig 取用）。
const (
	OutputLimitMaxTokens           OutputLimitParam = "max_tokens"
	OutputLimitMaxCompletionTokens OutputLimitParam = "max_completion_tokens"
	OutputLimitMaxOutputTokens     OutputLimitParam = "max_output_tokens"
)

// OutputLimitParamOf 返回协议声明的输出上限字段：只有一个字段的协议随协议定；OpenAI Chat
// Completions 由实测决定，记录的不是它认的两个字段之一时（换了协议、留着他协议的值）按
// 多数服务认的 max_tokens。幂等：归一与校验共用它。
func OutputLimitParamOf(protocol string, recorded OutputLimitParam) OutputLimitParam {
	switch protocol {
	case ProviderTypeAnthropicMessages:
		return OutputLimitMaxTokens
	case ProviderTypeOpenAIResponses:
		return OutputLimitMaxOutputTokens
	}
	if recorded == OutputLimitMaxTokens || recorded == OutputLimitMaxCompletionTokens {
		return recorded
	}
	return OutputLimitMaxTokens
}

// CallRole 是调用者角色：这次调用为谁而做。它同时是模型池的路由键与审计列
// （llm_invocation.role）的取值，两处共用这一份词表——所以定义在框架层：Router 按它选成员，
// 业务侧（agent、压缩、沉淀、对话）按它取模型，取值不许各写一份。
type CallRole string

const (
	CallPlanner    CallRole = "planner"    // 规划者
	CallExecutor   CallRole = "executor"   // 执行者
	CallEvaluator  CallRole = "evaluator"  // 评估者
	CallMonitor    CallRole = "monitor"    // 监察者
	CallCompaction CallRole = "compaction" // 一步推理内部的上下文压缩（蒸馏纪要）
	CallDistill    CallRole = "distill"    // 任务收尾的经验沉淀
	CallAssistant  CallRole = "assistant"  // 助手的回答；意图分类与会话标题这两个短调用也走它的模型池
	// CallDefault 是缺省池的键：某个角色没有配自己的池时用它。它不是调用者，不出现在审计里。
	CallDefault CallRole = "default"
)

// CallRoles 是全部调用者角色（不含缺省池）。按角色配池的界面与下发前的就绪检查共用这一份。
var CallRoles = []CallRole{CallPlanner, CallExecutor, CallEvaluator, CallMonitor, CallCompaction, CallDistill, CallAssistant}

// Valid 报告角色是否属于词表（含缺省池）。
func (r CallRole) Valid() bool {
	return r == CallDefault || slices.Contains(CallRoles, r)
}

// PoolMember 是一个角色的模型池里的一名成员：顺位，以及选择它所需的全部事实。
//
// 这些事实在 llmstore 侧一次读齐（读的是已缓存的 provider 行），所以选择本身不解密密钥；
// 只有被选中的那个才解析连接参数。顺位（Tier）是同一个角色内的次序：小的先用，同一顺位
// 之间并行分担负载。
type PoolMember struct {
	Code          string
	Tier          int  // 顺位：1 优先
	Enabled       bool // provider 是否启用
	HasKey        bool // 是否已设置密钥（不看明文）
	ContextWindow int  // 上下文窗口（token 数），历史预算的基准
	// Concurrency 是这一行自己声明的在途上限（0 = 不限），只用来估算负载（Router.loadScore）。
	// 真正生效的闸门是账号的生效上限（ProviderSpec.Concurrency）：它还要合并同一账号其它行的
	// 声明、取较小者，要明文密钥才算得出来，而快照里不分发密钥。
	Concurrency int
}

// RouterStore 是 Router 依赖的配置查询子集（业务侧适配实现）。
type RouterStore interface {
	// Pools 返回全部角色的模型池（角色 → 成员，按顺位升序）。缺省池以 CallDefault 为键。
	Pools(ctx context.Context) (map[CallRole][]PoolMember, error)
	// GetProviderSpec 解析一名成员的连接参数（密钥在此解密；框架不见密文与 cipher）。
	GetProviderSpec(ctx context.Context, code string) (ProviderSpec, error)
}
