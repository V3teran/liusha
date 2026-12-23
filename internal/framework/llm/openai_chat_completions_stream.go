package llm

import (
	"context"
	"fmt"

	openai "github.com/sashabaranov/go-openai"
)

// ─── StreamChat（Provider 桥接用可选能力） ─────────────────────────────────────

func (g *chatCompletionsGen) StreamChat(ctx context.Context, msgs []Message, tools []ToolSchema, opts GenerateOptions) (<-chan StreamEvent, error) {
	effort, err := g.reasoningEffort.forCall(opts.ReasoningEffort, "OpenAI Chat Completions")
	if err != nil {
		return nil, err
	}
	// 1. 准备请求参数
	creq, err := prepareChatCompletionsRequest(msgs, tools, g.model, g.supportsVision)
	if err != nil {
		return nil, err
	}
	if effort != "" {
		creq.ReasoningEffort = string(effort)
	}
	limit := g.limit.forCall(opts.MaxTokens)

	// 2. 创建流式请求（字段被拒在建流时即以 4xx 返回：按新结论改写后重建；输出上限过大则减半）
	setupCtx, capture := withResponseCapture(ctx)
	var stream *openai.ChatCompletionStream
	for compatTries := 0; ; {
		g.compat.apply(&creq, limit, opts.Temperature)
		stream, err = g.client.CreateChatCompletionStream(setupCtx, creq)
		if err != nil {
			if next, ok := g.limit.rejected(wrapChatCompletionsErr(err, nil), limit); ok {
				limit = next
				continue
			}
			if compatTries < maxCompatRetries && g.compat.adapt(err, &creq) {
				compatTries++
				continue
			}
		}
		break
	}
	if err != nil {
		// 与非流式同一份上下文：上游因请求形状拒绝时，排障不用回放就看得出序列长什么样。
		return nil, fmt.Errorf("openai chat completions stream (provider=%s, model=%s, msg_count=%d, tool_count=%d, shape=%s): %w",
			g.provider, g.model, len(creq.Messages), len(creq.Tools), messageShape(creq.Messages), wrapChatCompletionsErr(err, capture.Header()))
	}

	// 3. 启动异步处理
	ch := make(chan StreamEvent, 32)
	go processChatCompletionsStream(ctx, stream, ch)

	return ch, nil
}
