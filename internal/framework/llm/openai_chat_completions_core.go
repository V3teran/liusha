package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	openai "github.com/sashabaranov/go-openai"
)

// OpenAIChatCompletionsConfig 描述一个 OpenAI 兼容 provider 的连接参数。
// 密钥不在此结构——底层 *openai.Client 已带 apikey，由调用方从 ClientPool 注入。
type OpenAIChatCompletionsConfig struct {
	BaseURL string // 如 https://api.example.com/v1 ；空 = OpenAI 官方
	Model   string
	// Limit 是这个账户上这个模型的输出上限（ClientPool.OutputLimitFor 构造）：provider 配置的值，
	// 被上游嫌大而拒绝时自动下调。必填——单次最大输出是 provider 配置里的事实，适配器不替它猜。
	Limit          *OutputLimit
	SupportsVision bool // true=image_url 走 MultiContent 真识图；false=stripImagesToText 降级文本占位
	// ReasoningEffort 是思考深度，经 reasoning_effort 下发；空 = 不下发。
	ReasoningEffort ReasoningEffort
	// OutputLimitParam 是输出上限字段的初值（空 = max_tokens）；上游明确拒绝时自适应切换。
	OutputLimitParam OutputLimitParam
}

// chatCompletionsGen 实现 Generator，跨 OpenAI 协议族复用同一份逻辑。
//
// 无状态：tools 不再构造时绑定，而是每次 Generate(ctx, msgs, tools) 动态传入，
// 修复 v1 Factory 缓存 Generator 导致跨 task tools 错乱的并发 bug。
type chatCompletionsGen struct {
	client          *openai.Client
	model           string
	limit           *OutputLimit
	reasoningEffort ReasoningEffort
	provider        string
	supportsVision  bool           // 透传自 OpenAIChatCompletionsConfig.SupportsVision，控制 ContentParts 走 MultiContent vs 降级
	compat          *requestCompat // 可选请求字段的兼容结论（运行期自适应）
}

// maxCompatRetries 是同一请求因字段被拒而改写重发的上限（输出上限字段、温度、流式用量各一次）。
const maxCompatRetries = 3

// NewOpenAIChatCompletions 构造无状态 Generator。
//
// client 由调用方从 ClientPool 取（共享 HTTP 连接池）；tools 不在此绑定。
// providerCode 用作 Provider() / instrument 标记（如 "deepseek"）。
func NewOpenAIChatCompletions(_ context.Context, providerCode string, c OpenAIChatCompletionsConfig, client *openai.Client) (Generator, error) {
	if client == nil {
		return nil, errors.New("OpenAI Chat Completions: client 必填（从 ClientPool 取）")
	}
	if c.Model == "" {
		return nil, errors.New("OpenAI Chat Completions: Model 必填")
	}
	if c.Limit == nil {
		return nil, errors.New("OpenAI Chat Completions: 输出上限必填（ClientPool.OutputLimitFor）")
	}
	if !c.ReasoningEffort.Valid() {
		return nil, c.ReasoningEffort.invalidErr("OpenAI Chat Completions")
	}
	return &chatCompletionsGen{
		client:          client,
		model:           c.Model,
		limit:           c.Limit,
		reasoningEffort: c.ReasoningEffort,
		provider:        providerCode,
		supportsVision:  c.SupportsVision,
		compat:          newRequestCompat(c.OutputLimitParam),
	}, nil
}

// OutputLimitParam 返回生成器当前生效的输出上限字段（运行期自适应后的结论）。
func (g *chatCompletionsGen) OutputLimitParam() OutputLimitParam { return g.compat.outputLimitParam() }

// Provider / Model 满足 Generator。
func (g *chatCompletionsGen) Provider() string { return g.provider }
func (g *chatCompletionsGen) Model() string    { return g.model }

// Generate 发起一次 chat completion；tools 每次动态传入。
func (g *chatCompletionsGen) Generate(ctx context.Context, msgs []Message, tools []ToolSchema) (Result, error) {
	return g.GenerateWithOptions(ctx, msgs, tools, GenerateOptions{})
}

// GenerateWithOptions 实现 OptionsGenerator：按调用透传采样温度、思考深度等可选参数。
func (g *chatCompletionsGen) GenerateWithOptions(ctx context.Context, msgs []Message, tools []ToolSchema, opts GenerateOptions) (Result, error) {
	effort, err := g.reasoningEffort.forCall(opts.ReasoningEffort, "OpenAI Chat Completions")
	if err != nil {
		return Result{}, err
	}
	// 前置校验 messages 格式，防止 API 400 错误
	if err := validateMessagesForAPI(msgs); err != nil {
		// 尝试降级修复
		msgs = truncateMessagesToFit(msgs, 20) // 保留最近 20 轮对话
		if err := validateMessagesForAPI(msgs); err != nil {
			return Result{}, fmt.Errorf("messages 校验失败且无法修复: %w", err)
		}
	}

	openaiMsgs, err := toChatCompletionsMessages(msgs, g.supportsVision)
	if err != nil {
		return Result{}, fmt.Errorf("convert messages: %w", err)
	}
	openaiTools, err := toChatCompletionsTools(tools)
	if err != nil {
		return Result{}, fmt.Errorf("convert tools: %w", err)
	}

	req := openai.ChatCompletionRequest{
		Model:    g.model,
		Messages: openaiMsgs,
	}
	limit := g.limit.forCall(opts.MaxTokens)
	if len(openaiTools) > 0 {
		req.Tools = openaiTools
	}
	if effort != "" {
		req.ReasoningEffort = string(effort)
	}

	ctx, capture := withResponseCapture(ctx)
	var resp openai.ChatCompletionResponse
	for compatTries := 0; ; {
		g.compat.apply(&req, limit, opts.Temperature)
		resp, err = g.client.CreateChatCompletion(ctx, req)
		if err != nil {
			if next, ok := g.limit.rejected(wrapChatCompletionsErr(err, nil), limit); ok {
				limit = next
				continue // 上游嫌输出上限过大（模型的上限低于配置）：降一半重发
			}
			if compatTries < maxCompatRetries && g.compat.adapt(err, &req) {
				compatTries++
				continue // 上游明确拒绝了某个可选字段：按新结论改写后重发
			}
		}
		break
	}
	if err != nil {
		// 增强错误信息：消息数量 + roles 形状摘要，便于远程排障（4xx 多为序列形状问题）
		return Result{}, fmt.Errorf("openai chat completions generate (provider=%s, model=%s, msg_count=%d, tool_count=%d, shape=%s): %w",
			g.provider, g.model, len(openaiMsgs), len(openaiTools), messageShape(openaiMsgs), wrapChatCompletionsErr(err, capture.Header()))
	}
	if len(resp.Choices) == 0 {
		return Result{}, fmt.Errorf("openai chat completions generate（provider=%s, model=%s）: 0 choices: %w", g.provider, g.model, ErrUnexpectedResponse)
	}
	return fromChatCompletionsResponse(resp, g.provider, g.model), nil
}

// wrapChatCompletionsErr 把 openai SDK 错误归一为 *HTTPError（retry 分类按状态码工作）。
// SDK 有两种 HTTP 错误：错误体是协议的 JSON 时是 APIError，不是（网关的 HTML 错误页）时是
// RequestError——两种都带状态码，漏掉后者，502 不按瞬时故障重试、401 不按配置错误止损。
// SDK 的错误对象不带响应头：限流的恢复时刻优先取传输层记下的 Retry-After 头（header，
// 取不到为 nil），其次是错误体里写明的重置时间。
func wrapChatCompletionsErr(err error, header http.Header) error {
	if err == nil {
		return nil
	}
	code := 0
	var apiErr *openai.APIError
	var reqErr *openai.RequestError
	switch {
	case errors.As(err, &apiErr):
		code = apiErr.HTTPStatusCode
	case errors.As(err, &reqErr):
		code = reqErr.HTTPStatusCode
	}
	if code == 0 {
		return err
	}
	he := &HTTPError{Code: code, Inner: err}
	if code == http.StatusTooManyRequests {
		he.RetryAt = retryAtOf(header, err.Error(), time.Now())
	}
	return he
}
