package runtime

import (
	"context"
	"errors"
	"fmt"

	"github.com/V3teran/liusha/internal/framework/llm"
)

func (r *reactRuntime) toolFailureLimit(config *ReActConfig) int {
	if config.MaxConsecutiveToolFailures > 0 {
		return config.MaxConsecutiveToolFailures
	}
	return 8
}

// callLLM 调用 LLM。
//
// 修改链的产出收敛回 result.MessageHistory——压缩是检查点语义而非视图层变换：
// 权威历史以紧凑基座继续追加，超预算的被裁前缀连同其纪要一次性出清。若只把
// 压缩结果用于当次 wire 请求（历史原样保留），则每次调用都要重新压缩增长中的
// 同一历史——被裁前缀随之单调增长、纪要指纹次次 miss，蒸馏调用退化为每步一次；
// 且纪要永不入权威历史，「旧纪要折叠进新纪要」的链路整体失效。写回让两者一并
// 接活：两次压缩之间历史只增不压，纪要随权威历史进入下次被裁前缀。
func (r *reactRuntime) callLLM(
	ctx context.Context,
	config *ReActConfig,
	result *ReActResult,
) (*llmResponse, error) {
	// 应用消息预处理链（如果配置了）：产出即权威历史
	if config.MessageModifierChain != nil {
		converged, err := config.MessageModifierChain.Apply(ctx, result.MessageHistory)
		if err != nil {
			return nil, fmt.Errorf("message modifier chain failed: %w", err)
		}
		result.MessageHistory = converged
	}

	// 构建 LLM 请求（温度按调用透传——Validate 已保证 0-1，>0 才有意义下发）
	request := llm.Request{
		Messages:  result.MessageHistory,
		MaxTokens: config.MaxTokens,
	}
	if config.Temperature > 0 {
		t := config.Temperature
		request.Temperature = &t
	}

	// 添加工具定义（函数调用）
	if len(r.tools) > 0 {
		request.Tools = r.convertToolsToLLMFormat()
	}

	// 调用 LLM：有讲述者时走流式（逐段交出增量 + 聚合出同构 Response），
	// Provider 不支持流式则降级非流式 Complete。
	var response llm.Response
	var err error
	if config.Narrator != nil {
		response, err = r.callLLMStreaming(ctx, config, request)
	} else {
		response, err = config.LLMProvider.Complete(ctx, request)
	}
	if err != nil {
		return nil, err
	}

	// 解析响应
	return r.parseLLMResponse(response)
}

// llmResponse 是 LLM 响应的内部表示
type llmResponse struct {
	Content   string
	ToolCalls []llm.ToolCall // 参数已规整：一律是合法 JSON，可原样进历史回传
	// MalformedArgs 是参数无法修复成合法 JSON 的工具调用（ID → 解析错误）：不执行，
	// 把错误作为工具结果回给模型重试。
	MalformedArgs map[string]error
	// Thinking 是该轮扩展思考块（含回传签名；无思考为 nil）。
	Thinking *llm.ThinkingBlock
	// Usage 是该次调用的 token 用量（供 ReActResult.Usage 逐迭代累计）。
	Usage llm.Usage
	// FinishReason 是协议给出的结束原因（llm.HitOutputLimit 据此判定输出是否被上限截断）。
	FinishReason string
}

// convertToolsToLLMFormat 转换工具为 LLM 格式
func (r *reactRuntime) convertToolsToLLMFormat() []llm.ToolSchema {
	r.mu.RLock()
	defer r.mu.RUnlock()

	tools := make([]llm.ToolSchema, 0, len(r.tools))
	for _, tool := range r.tools {
		tools = append(tools, llm.ToolSchema{
			Name:        tool.Name(),
			Description: tool.Desc(),
			Parameters:  tool.Schema(),
		})
	}

	return tools
}

// callLLMStreaming 流式调用并聚合为完整响应：正文/思考增量分别即时交给讲述者
// （双通道分流），聚合口径与非流式一致
// （framework CollectStream 单一事实源）。Provider 无流式能力时降级 Complete
// （该轮无增量回调，整段思考经 llmResponse.Thinking 随终稿到达）。
func (r *reactRuntime) callLLMStreaming(
	ctx context.Context,
	config *ReActConfig,
	request llm.Request,
) (llm.Response, error) {
	ch, err := config.LLMProvider.Stream(ctx, request)
	if err != nil {
		if errors.Is(err, llm.ErrStreamingUnsupported) {
			// 降级不记日志：这一步没有增量，整段内容照常随响应到达、Step 照常交出。
			return config.LLMProvider.Complete(ctx, request)
		}
		return llm.Response{}, err
	}
	resp, err := llm.CollectStream(ctx, ch,
		func(text string) { config.Narrator.TextDelta(ctx, text) },
		func(text string) { config.Narrator.ThinkingDelta(ctx, text) },
	)
	if err != nil && llm.IsTransient(err) {
		// 流已建立、消费途中遇可重试的瞬时故障（限流 / 过载 / 网络抖动）：已产出的
		// 增量无法从通道回收，但本轮权威消息历史在成功前尚未写入，整体改走非流式
		// Complete（重试装饰器按退避表重试）是安全的——保全本轮之前已累积的多步推理，
		// 不必把整个动作交还重做。只对中途失败降级：建流失败已由重试装饰器处理过，
		// 不在此叠加第二层重试。
		return config.LLMProvider.Complete(ctx, request)
	}
	return resp, err
}
